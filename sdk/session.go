package sdk

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/tfukaza/zenloop/sdk/internal/checkpoint"

	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/internal/agentlifetime"
	"github.com/tfukaza/zenloop/sdk/internal/identity"
	"github.com/tfukaza/zenloop/sdk/internal/scheduler"
	"github.com/tfukaza/zenloop/sdk/internal/subagents"
	"github.com/tfukaza/zenloop/sdk/internal/telemetry"
	"github.com/tfukaza/zenloop/sdk/internal/view"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// Session is an instance of an agent
type Session struct {
	runtime     *sessionRuntime // Reference to global runtime
	id          string          // Session ID
	parentID    string          // Parent session ID
	instruction string          // Initial agent instruction
	mu          sync.Mutex

	lifecycle agentlifetime.Lifetime // Cancellation, in-flight work, and cleanup completion.
	telemetry telemetry.Agent

	activities map[AgentActivity]int // Dictionary of currently ongoing activities

	state              AgentState   // Current state of the agent session
	baseState          AgentState   // State to return to after an operation.
	activeTask         *sessionTask // Currently active task
	finishedTask       *sessionTask // Most recent completed task.
	backgroundToolRuns []*ToolRun   // Currently running background tools

	configuration agentConfiguration // Static configuration of the agent
	conversation  agentConversation  // Context window
	workQueue     agentWorkQueue     // Queue for incoming jobs like reading inbox
	agentContext  agentContext       // Metadata about the session and agent, such as agent ID

	cleanup agentCleanup // Coordinates cleanup state and events

	sessionCallbacks []*SessionCallbacks

	views view.Agent
}

// newNode creates an unassigned agent that is not yet published.
func newNode(s *sessionRuntime, parentID, id string, parentCtx context.Context) *Session {
	return &Session{state: AgentUnassigned, runtime: s, parentID: parentID, id: id, lifecycle: agentlifetime.New(parentCtx)}
}

// ID returns the immutable readable identity of this runtime instance.
func (a *Session) ID() string { return a.id }

// WorkingDir returns the shared runtime working directory.
func (a *Session) WorkingDir() string { return a.runtime.files.WorkingDir() }

// Files borrows the shared runtime filesystem. Shutdown closes it after owned work finishes.
func (a *Session) Files() *workspace.FS { return a.runtime.files }

// NewID allocates a readable identifier in the session's identity namespace.
// A messaging session without durable IDs uses its broker's authority. Allocation may perform I/O;
// cancellation or authority failure returns an error, never a local fallback.
func (s *sessionRuntime) NewID(ctx context.Context, prefix string) (string, error) {
	if ctx == nil {
		return "", errNilContext
	}
	s.mu.Lock()
	if s.closedLocked() {
		s.mu.Unlock()
		return "", ErrSessionClosed
	}
	s.inFlightWork.Add(1)
	s.mu.Unlock()
	defer s.inFlightWork.Done()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer cancel()
	defer stop()
	return s.ids.Session.Next(ctx, prefix)
}

// NewID allocates an identity within the shared runtime.
func (a *Session) NewID(ctx context.Context, prefix string) (string, error) {
	return a.runtime.NewID(ctx, prefix)
}

// SessionConfig holds session-wide settings. Limits are per agent, not shared caps.
type SessionConfig struct {
	// Callbacks registers hooks on the root session. See SessionCallbacks for scope.
	Callbacks SessionCallbacks
	// Checkpoint commits durable state before it becomes visible. It must not
	// call into the session. Calls are serialized and may hold admission locks.
	Checkpoint  func(Checkpoint) error
	Hibernation HibernationConfig
	// RestoreAgent rebinds a saved child carrying a host recipe.
	RestoreAgent func(context.Context, AgentCheckpoint) (*Agent, error)
	Tracing      *tracing.Provider
	Logger       *slog.Logger
	Policy       capability.Policy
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
	WorkQueue     WorkQueueConfig
	WorkLimits    WorkLimits
}

// sessionRuntime is an in-process task context. Its backend context, rather than a
// request or Wait context, owns the lifetime of its background work. Do not copy.
type sessionRuntime struct {
	managedPaths view.WorkspaceRegistry
	checkpoint   *checkpoint.Sink[Checkpoint]
	hibernation  HibernationConfig

	tracing *tracing.Provider
	trace   *tracing.Trace
	logger  *slog.Logger
	policy  capability.Policy

	agents          []*Session
	agentIndex      map[string]*Session
	work            []*ToolRun
	workLimits      WorkLimits
	runningTools    int
	childrenPending subagents.Reservations
	transcriptDir   string
	observerMu      sync.Mutex
	observers       map[*Subscription]struct{}
	scheduler       scheduler.Loop
	files           *workspace.FS
	docsRoot        string
	id              string
	ids             identity.Allocators
	ctx             context.Context
	cancel          context.CancelFunc
	mu              sync.Mutex
	shutdownStarted bool
	root            *Session
	limits          QueueLimits
	workQueueConfig WorkQueueConfig
	broker          messaging.Broker

	inFlightWork sync.WaitGroup
	done         chan struct{}
	shutdownErr  error
}

// NewSession snapshots the root definition and settings and creates an unassigned
// root. It makes no model requests and returns no usable session on failure.
func NewSession(backendCtx context.Context, root *Agent, cfg SessionConfig) (*Session, error) {
	return openSession(backendCtx, root, cfg, nil)
}

// RestoreSession binds saved state to the supplied definition graph.
// It never schedules recovered input or reruns interrupted work.
func RestoreSession(backendCtx context.Context, root *Agent, cfg SessionConfig, state RestoreState) (*Session, error) {
	if len(state.Agents) == 0 || state.Agents[0].ParentID != "" || !checkpoint.ValidIdentity(state.Agents[0].ID) {
		return nil, &ConfigError{fmt.Errorf("restore requires a saved root agent")}
	}
	for _, agent := range state.Agents {
		if err := agent.ValidateDefinitionPath(); err != nil {
			return nil, &ConfigError{err}
		}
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
	if err := cfg.Callbacks.validate(); err != nil {
		return nil, &ConfigError{err}
	}
	if cfg.Hibernation.IdleTimeout < 0 || (cfg.Hibernation.IdleTimeout > 0 && (cfg.Hibernation.ReadContext == nil || cfg.Checkpoint == nil)) {
		return nil, &ConfigError{fmt.Errorf("hibernation requires a nonnegative timeout and durable context storage")}
	}
	if err := cfg.Policy.Validate(); err != nil {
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
	workQueueConfig := cfg.WorkQueue
	workQueueConfig.Limits, err = workQueueConfig.Limits.resolve()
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
	s := &sessionRuntime{tracing: cfg.Tracing, logger: cfg.Logger, done: make(chan struct{}), policy: cfg.Policy.Clone(), files: files, docsRoot: cfg.DocsRoot, id: identity.Opaque(), ctx: ctx, cancel: cancel, limits: limits, workQueueConfig: workQueueConfig, workLimits: workLimits, transcriptDir: cfg.TranscriptDir, agentIndex: make(map[string]*Session)}
	s.managedPaths.ReserveHost(cfg.ManagedPaths)
	var reserveIDs func(context.Context, int) ([]string, error)
	if cfg.Messaging != nil {
		reserveIDs = cfg.Messaging.ReserveIDs
	}
	s.ids = identity.New(reserveIDs, cfg.Checkpoint != nil || saved != nil)
	s.checkpoint = checkpoint.New(cfg.Checkpoint, ErrCheckpoint)
	s.hibernation = cfg.Hibernation
	s.broker = cfg.Messaging
	defer func() {
		if err == nil {
			return
		}
		cancel()
		for _, agent := range s.agents {
			agent.discard()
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
	if callbacks := cfg.Callbacks.clone(); !callbacks.empty() {
		a.sessionCallbacks = []*SessionCallbacks{&callbacks}
	}
	s.agents = []*Session{a}
	s.agentIndex[a.id] = a
	if saved != nil {
		if saved.Agents[0].State == AgentDeleted {
			return nil, fmt.Errorf("saved root agent was deleted")
		}
		if err := a.restoreCheckpoint(saved.Agents[0]); err != nil {
			return nil, err
		}
		if err := s.restoreAgents(*saved, cfg.RestoreAgent); err != nil {
			return nil, err
		}
		if err := s.restoreOutcomes(*saved); err != nil {
			return nil, err
		}
	}
	for _, agent := range s.agents {
		if err := agent.openTranscript(cfg.TranscriptDir); err != nil {
			return nil, err
		}
		if s.broker != nil && agent.state != AgentFailed {
			agent.workQueue.inbox, err = s.broker.Register(ctx, agent.id)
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
	s.ctx, s.trace = cfg.Tracing.StartTrace(s.ctx, a.id)
	for _, agent := range s.agents {
		agent.lifecycle.Context = tracing.WithContext(agent.lifecycle.Context, tracing.Context(s.ctx))
		agent.lifecycle.Context = agent.telemetry.Start(agent.lifecycle.Context, s.tracing, agent.id, "")
		if agent.workQueue.inbox != nil {
			s.watchInbox(agent)
		}
	}
	s.inFlightWork.Add(1)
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
