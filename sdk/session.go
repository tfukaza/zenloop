package sdk

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"log/slog"
	"sync"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/wordid"
	"github.com/tfukaza/zenloop/sdk/work"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func newInternalID() string { return rand.Text() }

// SessionConfig holds session-wide settings. Limits are per agent, not shared caps.
type SessionConfig struct {
	// Checkpoint commits durable state before it becomes visible. It must not
	// call into the session. Calls are serialized and may hold admission locks.
	Checkpoint  func(Checkpoint) error
	Hibernation HibernationConfig
	// RestoreAgent rebinds a saved child carrying a host recipe.
	RestoreAgent func(context.Context, AgentCheckpoint) (*Agent, error)
	Tracing      *tracing.Provider
	Logger       *slog.Logger
	Policy       CapabilityPolicy
	// DocsRoot is an optional workspace-relative documentation directory.
	DocsRoot string
	// ManagedPaths identifies host-owned workspace paths reserved from model tools.
	ManagedPaths []workspace.Rule

	// RootedWorkspace constrains host filesystem access to the working directory.
	RootedWorkspace bool
	// ToolLifetime optionally ends the runtime when its execution resource exits.
	ToolLifetime  <-chan struct{}
	WorkingDir    string // Empty leaves the session without a host filesystem.
	TranscriptDir string
	QueueLimits   QueueLimits
	Messaging     messaging.Broker
	Delivery      DeliveryConfig
	WorkLimits    WorkLimits
}

// sessionRuntime is an in-process task context. Its backend context, rather than a
// request or Wait context, owns the lifetime of its background work. Do not copy.
type sessionRuntime struct {
	managedMu        sync.Mutex
	managedPaths     map[managedPath]struct{}
	checkpoint       func(Checkpoint) error
	hibernation      HibernationConfig
	checkpointMu     sync.Mutex
	checkpointErr    error
	durableIDs       bool
	tracing          *tracing.Provider
	trace            *tracing.Trace
	logger           *slog.Logger
	policy           CapabilityPolicy
	tasks            []*Task
	deletions        int
	deletionErr      error
	agents           []*Session
	agentIndex       map[string]*Session
	work             []work.Handle
	workLimits       WorkLimits
	runningTools     int
	runningTasks     int
	runningSubagents int
	initializing     int
	transcriptDir    string
	observerMu       sync.Mutex
	observers        map[*Subscription]struct{}
	noticeMu         sync.Mutex
	changed          chan struct{}
	files            *workspace.FS
	docsRoot         string
	id               string
	ids              wordid.Allocator
	ctx              context.Context
	cancel           context.CancelFunc
	mu               sync.Mutex
	closed           bool
	root             *Session
	limits           QueueLimits
	delivery         DeliveryConfig
	inbox            messaging.Agent
	broker           messaging.Broker
	wake             chan struct{}
	workers          sync.WaitGroup
	shutdownOnce     sync.Once
	done             chan struct{}
	shutdownErr      error
}

// NewSession snapshots the root definition and session settings, then creates an idle
// session. It makes no model requests and returns no usable session on failure.
func NewSession(backendCtx context.Context, root *Agent, cfg SessionConfig) (*Session, error) {
	return openSession(backendCtx, root, cfg, nil)
}

// RestoreSession binds saved state to the supplied definition graph and creates an
// idle runtime. It never schedules recovered input or reruns interrupted work.
func RestoreSession(backendCtx context.Context, root *Agent, cfg SessionConfig, state RestoreState) (*Session, error) {
	if len(state.Agents) == 0 || state.Agents[0].ParentID != "" || !validCheckpointIdentity(state.Agents[0].ID) {
		return nil, &ConfigError{fmt.Errorf("restore requires a saved root agent")}
	}
	return openSession(backendCtx, root, cfg, &state)
}

func openSession(backendCtx context.Context, root *Agent, cfg SessionConfig, saved *RestoreState) (_ *Session, err error) {
	if backendCtx == nil {
		return nil, &ConfigError{Err: errNilContext}
	}
	if root == nil {
		return nil, &ConfigError{fmt.Errorf("root agent definition is required")}
	}
	if cfg.Hibernation.IdleTimeout < 0 || (cfg.Hibernation.IdleTimeout > 0 && (cfg.Hibernation.ReadContext == nil || cfg.Checkpoint == nil)) {
		return nil, &ConfigError{fmt.Errorf("hibernation requires a nonnegative timeout and durable context storage")}
	}
	if err := cfg.Policy.validate(); err != nil {
		return nil, &ConfigError{err}
	}
	limits, err := cfg.QueueLimits.resolve()
	if err != nil {
		return nil, &ConfigError{err}
	}
	workLimits, err := cfg.WorkLimits.resolve()
	if err != nil {
		return nil, &ConfigError{err}
	}
	delivery := cfg.Delivery
	delivery.Limits, err = delivery.Limits.resolve()
	if err != nil {
		return nil, &ConfigError{err}
	}
	openWorkspace := workspace.Open
	if cfg.RootedWorkspace {
		openWorkspace = workspace.OpenRooted
	}
	var files *workspace.FS
	if cfg.WorkingDir != "" {
		files, err = openWorkspace(cfg.WorkingDir)
		if err != nil {
			return nil, &ConfigError{fmt.Errorf("working directory: %w", err)}
		}
	}
	ctx, cancel := context.WithCancel(backendCtx)
	s := &sessionRuntime{tracing: cfg.Tracing, logger: cfg.Logger, done: make(chan struct{}), policy: cfg.Policy.clone(), files: files, docsRoot: cfg.DocsRoot, id: newInternalID(), ctx: ctx, cancel: cancel, limits: limits, delivery: delivery, wake: make(chan struct{}, 1), changed: make(chan struct{}), workLimits: workLimits, transcriptDir: cfg.TranscriptDir, agentIndex: make(map[string]*Session)}
	s.managedPaths = make(map[managedPath]struct{})
	for _, rule := range cfg.ManagedPaths {
		s.managedPaths[managedPath{Path: rule.Path, Tree: rule.Tree, Container: rule.Container, HostOnly: !rule.Container}] = struct{}{}
	}
	s.ids = wordid.Local()
	if cfg.Messaging != nil {
		s.ids = wordid.NewAllocator(cfg.Messaging.ReserveIDs)
	}
	s.checkpoint = cfg.Checkpoint
	s.hibernation = cfg.Hibernation
	s.durableIDs = cfg.Checkpoint != nil || saved != nil
	s.broker = cfg.Messaging
	defer func() {
		if err == nil {
			return
		}
		cancel()
		cleanup := context.WithoutCancel(ctx)
		for _, agent := range s.agents {
			if agent.inbox != nil {
				_ = s.broker.Unregister(cleanup, agent.id)
			}
			_ = agent.closeTranscript()
		}
		_ = files.Close()
	}()
	var id string
	if saved != nil {
		id = saved.Agents[0].ID
	}
	a, err := newAgent(s, root, id)
	if err != nil {
		return nil, err
	}
	s.id = a.id
	s.root = a
	s.agents = []*Session{a}
	s.agentIndex[a.id] = a
	if saved != nil {
		if saved.Agents[0].Status == AgentDeleted || saved.Agents[0].Status == AgentDeleting {
			return nil, fmt.Errorf("saved root agent was deleted")
		}
		if err := a.restoreCheckpoint(saved.Agents[0]); err != nil {
			return nil, err
		}
		if err := s.restoreAgents(*saved, cfg.RestoreAgent); err != nil {
			return nil, err
		}
		s.restoreOutcomes(*saved)
	}
	for _, agent := range s.agents {
		if err := agent.openTranscript(cfg.TranscriptDir); err != nil {
			return nil, err
		}
		if s.broker != nil && !agent.failed {
			agent.inbox, err = s.broker.Register(ctx, agent.id)
			if err != nil {
				return nil, err
			}
		}
	}
	if saved == nil {
		if err := a.commitAgentLocked(); err != nil {
			return nil, err
		}
	}
	s.inbox = a.inbox
	s.ctx, s.trace = cfg.Tracing.StartTrace(s.ctx, a.id)
	for _, agent := range s.agents {
		agent.ctx = tracing.WithContext(agent.ctx, tracing.Context(s.ctx))
		agent.ctx, agent.span = s.tracing.StartSpan(agent.ctx, tracing.Operation{Name: agent.id, Kind: tracing.KindSession})
		if agent.inbox != nil {
			s.watchInbox(agent)
		}
	}
	s.workers.Add(1)
	go s.schedule()
	context.AfterFunc(ctx, s.Cancel)
	if cfg.ToolLifetime != nil {
		go func() {
			select {
			case <-cfg.ToolLifetime:
				s.Cancel()
			case <-ctx.Done():
			}
		}()
	}
	return a, nil
}

// WorkingDir returns the session directory resolved at construction.
func (s *sessionRuntime) WorkingDir() string { return s.files.WorkingDir() }

// Files borrows the session's retained filesystem root. Callers must not close it.
// runtime.Close closes the filesystem after owned work finishes; later operations
// on the borrowed filesystem fail with os.ErrClosed.
func (s *sessionRuntime) Files() *workspace.FS { return s.files }

func (s *sessionRuntime) ID() string { return s.id }

func (s *sessionRuntime) Root() *Session { return s.root }

// Agents returns snapshots of retained agents, including idle agents.
func (s *sessionRuntime) Agents() []AgentSnapshot {
	s.mu.Lock()
	agents := append([]*Session(nil), s.agents...)
	s.mu.Unlock()
	out := make([]AgentSnapshot, 0, len(agents))
	for _, a := range agents {
		out = append(out, a.Snapshot())
	}
	return out
}

// Agent looks up a retained runtime instance.
func (s *sessionRuntime) Agent(id string) (*Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.agentIndex[id]
	return a, ok
}

// Start admits exactly one user message and starts the root asynchronously.
// Busy, closed, and failed agents reject admission without modifying history.

// Cancel requests cancellation of all work and permanently closes admission.
// Retained agents and tasks remain inspectable. It does not wait for cleanup.
func (s *sessionRuntime) Cancel() {
	s.mu.Lock()
	s.cancelLocked()
	s.mu.Unlock()
	s.signal()
}

// cancelLocked fences admission before starting shared cleanup. runtime.mu is held.
func (s *sessionRuntime) cancelLocked() {
	if !s.closed {
		s.closed = true
		s.cancel()
		for _, a := range s.agents {
			a.mu.Lock()
			a.rejectPending(ErrSessionClosed)
			a.mu.Unlock()
		}
	}
	s.shutdownOnce.Do(func() { go s.finishShutdown() })
}

// Closed reports whether admission has ended, independently of agent activity.
func (s *sessionRuntime) Closed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed || s.ctx.Err() != nil
}

// Done closes after session shutdown and all owned cleanup have completed.
// Idle retained agents keep it open. Use Wait to retrieve the cleanup error.
func (s *sessionRuntime) Done() <-chan struct{} { return s.done }

// Wait observes session shutdown without requesting it. Root deletion, Cancel,
// Close, or backend cancellation ends the session. Its context limits this waiter
// only. Repeated waits return the same cleanup error; task results stay on Task.Wait.
func (s *sessionRuntime) Wait(ctx context.Context) error {
	if ctx == nil {
		return errNilContext
	}
	select {
	case <-s.done:
	default:
		select {
		case <-s.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.shutdownErr
}

// Close requests shutdown and joins the same cleanup as Wait. The context limits
// waiting only; shutdown continues after it expires. Do not call synchronously
// from a session-owned callback or tool; request Cancel and wait from the host.
func (s *sessionRuntime) Close(ctx context.Context) error {
	if ctx == nil {
		return errNilContext
	}
	s.Cancel()
	return s.Wait(ctx)
}

func (s *sessionRuntime) finishShutdown() {
	s.mu.Lock()
	agents := append([]*Session(nil), s.agents...)
	s.mu.Unlock()
	for _, a := range agents {
		a.mu.Lock()
		editing := a.editing
		a.mu.Unlock()
		if editing != nil {
			<-editing
		}
	}
	s.workers.Wait()
	s.mu.Lock()
	agents = append([]*Session(nil), s.agents...)
	deletionErr := s.deletionErr
	s.mu.Unlock()
	cleanupCtx := context.WithoutCancel(s.ctx)
	var closeErr error
	for _, a := range agents {
		a.mu.Lock()
		nodeErr := a.closeErr
		a.mu.Unlock()
		if a.inbox != nil {
			err := s.broker.Unregister(cleanupCtx, a.id)
			if !errors.Is(err, messaging.ErrUnregistered) && !errors.Is(err, messaging.ErrClosed) {
				nodeErr = errors.Join(nodeErr, err)
			}
		}
		a.mu.Lock()
		valid := a.history.validate() == nil
		a.mu.Unlock()
		if valid {
			_, err := a.drainCompletions(cleanupCtx)
			nodeErr = errors.Join(nodeErr, err)
		}
		a.mu.Lock()
		a.closeErr = errors.Join(nodeErr, a.closeTranscript())
		closeErr = errors.Join(closeErr, a.closeErr)
		nodeErr = a.closeErr
		a.mu.Unlock()
		s.mu.Lock()
		a.recordCleanupLocked(nodeErr)
		s.mu.Unlock()
	}
	s.shutdownErr = errors.Join(closeErr, deletionErr, s.files.Close(), s.checkpointFailure())
	for _, agent := range agents {
		agent.span.End(tracing.Result{Outcome: "success"})
	}
	s.trace.End()
	s.closeObservers()
	for _, a := range agents {
		a.mu.Lock()
		a.closed = true
		if a.closeDone == nil {
			a.closeDone = make(chan struct{})
		}
		a.doneOnce.Do(func() { close(a.closeDone) })
		a.mu.Unlock()
	}
	close(s.done)
	s.signalIdleChange()
}

type AgentStatus string

const (
	AgentDeleting AgentStatus = "deleting"
	AgentDeleted  AgentStatus = "deleted"
	AgentIdle     AgentStatus = "idle"
	AgentRunning  AgentStatus = "running"
	AgentFailed   AgentStatus = "failed"
	AgentStopped  AgentStatus = "stopped"
)

type AgentSnapshot struct {
	ID             string
	SessionID      string
	ParentID       string // Empty for the root.
	Name           string
	Description    string
	Parameters     agentctx.AgentParameters
	Subagents      []agentctx.SubagentInfo
	Status         AgentStatus
	ActiveTaskID   string
	TaskCount      int
	Hibernated     bool
	ResidencyError string
}

func (a *Session) Snapshot() AgentSnapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.snapshotLocked()
}

func (a *Session) snapshotLocked() AgentSnapshot {
	snapshot := AgentSnapshot{ParentID: a.parentID, ID: a.id, SessionID: a.session.id, Name: a.name, Description: a.description, Parameters: a.parameters, Subagents: subagentInfos(a.preparedDefinition), Status: AgentIdle, TaskCount: len(a.tasks)}
	snapshot.Hibernated = a.sleeping
	if a.residencyErr != nil {
		snapshot.ResidencyError = a.residencyErr.Error()
	}
	if a.suppressResume {
		snapshot.Status = AgentStopped
	}
	if a.failed {
		snapshot.Status = AgentFailed
	}
	if a.active != nil {
		snapshot.Status = AgentRunning
		snapshot.ActiveTaskID = a.active.id
	}
	if a.deleting {
		snapshot.Status = AgentDeleting
		select {
		case <-a.deleted:
			snapshot.Status = AgentDeleted
		default:
		}
	}
	return snapshot
}
