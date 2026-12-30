package sdk

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/internal/identity"
	"github.com/tfukaza/zenloop/sdk/internal/lifecycle"
	"github.com/tfukaza/zenloop/sdk/internal/workspaceview"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/work"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// Session owns one agent's conversation and task lifecycle. Do not copy it.
type Session struct {
	fileView workspaceview.Cache
	// Identity and lifetime are established before the agent is published.
	span               *tracing.Span
	session            *sessionRuntime
	started            bool
	initialInstruction string
	teardown           lifecycle.Teardown
	// closeDone is the agent's cleanup boundary for a child and the shared
	// runtime's shutdown boundary for the root.
	closeDone <-chan struct{}
	released  bool
	// The subtree failures are guarded by session.mu.
	subtreeCleanup  cleanupErrors
	subtreeDeletion cleanupErrors
	barrier         []*Task
	id              string
	parentID        string
	forked          bool
	forkRootBinding bool
	ctx             context.Context
	cancel          context.CancelFunc
	workers         sync.WaitGroup

	invoked []work.Handle // Guarded by session.mu.

	// mu protects runtime state. Graph/admission changes acquire session.mu first.
	mu sync.Mutex
	*preparedDefinition
	turnBase             *preparedDefinition
	turnPrepared         *preparedDefinition
	loadedTools          map[string]bool
	toolExposureVersions map[string]uint64
	toolSessionBindings  map[string]string
	pendingLoads         map[string]bool
	inbox                messaging.Agent
	inboxVersion         uint64
	awaitAssignment      bool
	inboxChecked         uint64
	active               *Task
	tasks                []*Task
	failed               bool
	suppressResume       bool
	scheduling           bool
	continuation         bool
	// unrecordable is set when recording a completion failed for a reason other
	// than this agent's shutdown; the scheduler then stops retrying it.
	unrecordable bool

	history      messageList
	idleSince    time.Time
	sleeping     bool
	waking       *wakeAttempt
	residencyErr error
	observation  *ModelObservation
	editing      chan struct{}
	transcript   *transcriptLog

	pending               []pendingOperation
	pendingBytes          int
	completions           []completion
	runtimeCatalog        map[string]RuntimeCatalogFact
	runtimeChannels       map[string]RuntimeCatalogFact
	runtimeChannelVersion uint64
	runtimeChannelsListed bool
	runtimeRevision       uint64
	runtimeSeeded         bool
	liveNotices           []*SystemNotice

	deleteErr cleanupErrors
}

// newNode creates an agent of the runtime that is not yet published. Its
// completion channels exist from construction, so no later path creates them.
func newNode(s *sessionRuntime, parentID, id string, ctx context.Context, cancel context.CancelFunc) *Session {
	a := &Session{session: s, parentID: parentID, id: id, ctx: ctx, cancel: cancel, teardown: lifecycle.NewTeardown()}
	a.closeDone = a.teardown.Closed()
	if parentID == "" {
		a.closeDone = s.done
	}
	return a
}

// ID returns the immutable readable identity of this runtime instance.
func (a *Session) ID() string { return a.id }

// WorkingDir returns the shared runtime working directory.
func (a *Session) WorkingDir() string { return a.session.files.WorkingDir() }

// Files borrows the shared runtime filesystem. Shutdown closes it after owned work finishes.
func (a *Session) Files() *workspace.FS { return a.session.files }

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
	s.workers.Add(1)
	s.mu.Unlock()
	defer s.workers.Done()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer cancel()
	defer stop()
	return s.ids.Session.Next(ctx, prefix)
}

// NewID allocates an identity within the shared runtime.
func (a *Session) NewID(ctx context.Context, prefix string) (string, error) {
	return a.session.NewID(ctx, prefix)
}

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
	Delivery      DeliveryConfig
	WorkLimits    WorkLimits
}

// sessionRuntime is an in-process task context. Its backend context, rather than a
// request or Wait context, owns the lifetime of its background work. Do not copy.
type sessionRuntime struct {
	managedPaths     workspaceview.Registry
	checkpoint       func(Checkpoint) error
	hibernation      HibernationConfig
	checkpointMu     sync.Mutex
	checkpointErr    error
	tracing          *tracing.Provider
	trace            *tracing.Trace
	logger           *slog.Logger
	policy           capability.Policy
	tasks            []*Task
	agents           []*Session
	agentIndex       map[string]*Session
	work             []work.Handle
	workLimits       WorkLimits
	runningTools     int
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
	ids              identity.Allocators
	ctx              context.Context
	cancel           context.CancelFunc
	mu               sync.Mutex
	closed           bool
	root             *Session
	limits           QueueLimits
	delivery         DeliveryConfig
	broker           messaging.Broker
	wake             chan struct{}
	workers          sync.WaitGroup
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
	s := &sessionRuntime{tracing: cfg.Tracing, logger: cfg.Logger, done: make(chan struct{}), policy: cfg.Policy.Clone(), files: files, docsRoot: cfg.DocsRoot, id: identity.Opaque(), ctx: ctx, cancel: cancel, limits: limits, delivery: delivery, wake: make(chan struct{}, 1), changed: make(chan struct{}), workLimits: workLimits, transcriptDir: cfg.TranscriptDir, agentIndex: make(map[string]*Session)}
	s.managedPaths.ReserveHost(cfg.ManagedPaths)
	var reserveIDs func(context.Context, int) ([]string, error)
	if cfg.Messaging != nil {
		reserveIDs = cfg.Messaging.ReserveIDs
	}
	s.ids = identity.New(reserveIDs, cfg.Checkpoint != nil || saved != nil)
	s.checkpoint = cfg.Checkpoint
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
