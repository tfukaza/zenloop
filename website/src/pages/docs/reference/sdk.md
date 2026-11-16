---
layout: ../../../layouts/Docs.astro
title: "sdk API"
---

# sdk API


Import `github.com/tfukaza/zenloop/sdk`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk)

```go
package sdk // import "github.com/tfukaza/zenloop/sdk"

Package sdk provides a small, headless agent loop. The core imports no vendor
SDKs.

VARIABLES

var (
	ErrNotStarted       = errors.New("session has not started")
	ErrParentNotStarted = errors.New("parent session has not started")
	ErrAgentDeleted     = errors.New("agent is deleted")
	ErrSessionClosed    = errors.New("session is closed")
	ErrBusy             = errors.New("agent already has an active task")
	ErrAgentFailed      = errors.New("agent cannot resume after a failed task")
	// ErrAgentStopped requires an explicit Start after task cancellation.
	ErrAgentStopped    = errors.New("agent is stopped; call Start to resume")
	ErrModelCallLimit  = errors.New("model-call limit exhausted")
	ErrInvalidResponse = errors.New("invalid model response")
	ErrOutputLimit     = errors.New("model output limit reached")
	ErrRefusal         = errors.New("model refused the request")
	ErrBlocked         = errors.New("model response blocked")
)
var ErrEditorExpired = errors.New("context editor is no longer active")
    ErrEditorExpired indicates that an editor escaped its callback.

var ErrTokenCountingUnsupported = model.ErrTokenCountingUnsupported
    ErrTokenCountingUnsupported means no native counter is available.

var ErrWorkCapacity = errors.New("background work capacity exceeded")
    ErrWorkCapacity means an active-work admission limit has been reached.


FUNCTIONS

func DefaultFormatDelivery(ctx DeliveryContext) (string, error)
    DefaultFormatDelivery preserves message identity, sender, destination and
    body in user-role text. It checks the complete byte budget before allocating
    output.

func DefaultShouldDeliver(ctx DeliveryContext) (bool, error)
    DefaultShouldDeliver permits the complete eligible batch unless canceled.

func DefaultShouldWake(ctx DeliveryContext) (bool, error)
    DefaultShouldWake permits eligible inbox work to wake an idle agent.

func DefaultSystemMetadata(ctx PromptContext) (string, error)
    DefaultSystemMetadata describes the configured agent and working directory.
    Call it from a custom callback to extend the default metadata.


TYPES

type AfterDeliveryCallback func(DeliveryResultContext)
    AfterDeliveryCallback observes the final outcome of one reserved batch, even
    when a gate rejects it or cancellation interrupts delivery. It completes
    before the agent reservation is released and cannot change the recorded
    outcome.

type AfterModelCallback func(ModelResultContext)
    AfterModelCallback observes a primary model attempt, including a BeforeModel
    rejection. It does not observe auxiliary calls made by application
    callbacks.

type AfterTaskCallback func(TaskResultContext)
    AfterTaskCallback observes the frozen terminal outcome before Wait
    completes. It runs even after cancellation and cannot change the outcome.

type AfterToolCallback func(ToolResultContext)
    AfterToolCallback observes actual execution, including background
    completion. It runs before the result is published and may overlap other
    tool callbacks.

type Agent struct {
	// Clients is an immutable registry; nil children inherit their parent registry.
	Clients *model.ClientSet `json:"-"`

	Policy       CapabilityPolicy
	Capabilities CapabilityUpdate
	Name         string
	Description  string
	// CatalogKey is an opaque content identity assigned by a catalog loader.
	// Empty identifies a host-owned recipe that catalog refresh must preserve.
	CatalogKey string
	// OutputSchema requires completion through submit_result. Nil selects text
	// output; nonnil schemas must have an object root. Construction snapshots it.
	OutputSchema map[string]any
	Parameters   agentctx.AgentParameters
	Tools        []tool.Tool
	Skills       []skill.Definition
	Callbacks    AgentCallbacks
	Subagents    []*Agent
}
    Agent is a reusable recipe. Assemble it before session construction.
    NewSession validates and snapshots the reachable definition graph, including
    cycles and shared references. Do not mutate definitions during construction.
    Use Update to reconfigure a runtime agent; edits to source recipes have
    no effect. Model and tool implementations and callback captures remain
    application-owned and shared.

type AgentCallbacks struct {
	Configure        ConfigureCallback
	PrepareContext   PrepareContextCallback
	ManageContext    ManageContextCallback
	BeforeModel      []BeforeModelCallback
	AfterModel       []AfterModelCallback
	BeforeTask       []BeforeTaskCallback
	AfterTask        []AfterTaskCallback
	BeforeTool       []BeforeToolCallback
	AfterTool        []AfterToolCallback
	BeforeDelivery   []BeforeDeliveryCallback
	AfterDelivery    []AfterDeliveryCallback
	ShouldDeliver    ShouldDeliverCallback
	ShouldWake       ShouldWakeCallback
	FormatDelivery   FormatDeliveryCallback
	ReviewTaskResult ReviewTaskResultCallback
	SystemPrompt     SystemPromptCallback
	SystemMetadata   SystemMetadataCallback
	OnEvent          []EventCallback
}
    AgentCallbacks lists optional behavior. Nil prompt/metadata callbacks select
    their static/default guidance; nil decisions allow progress. Other nil hooks
    do nothing. Hook lists run in declaration order; nil entries are invalid.
    Before hooks stop at the first error; After hooks observe and cannot alter
    outcomes. Definitions and updates snapshot lists; captured application state
    stays shared. Callbacks run outside state locks and must honor cancellation
    and not panic. Tool hooks may overlap. OnEvent alone is serialized per
    agent. Shared captures require synchronization; never wait for work that
    depends on this hook returning.

type AgentCallbacksUpdate struct {
	Configure      *ConfigureCallback
	PrepareContext *PrepareContextCallback
	ManageContext  *ManageContextCallback
	BeforeModel    *[]BeforeModelCallback
	AfterModel     *[]AfterModelCallback
	BeforeTask     *[]BeforeTaskCallback
	AfterTask      *[]AfterTaskCallback
	BeforeTool     *[]BeforeToolCallback
	AfterTool      *[]AfterToolCallback
	BeforeDelivery *[]BeforeDeliveryCallback
	AfterDelivery  *[]AfterDeliveryCallback
	ShouldDeliver  *ShouldDeliverCallback
	ShouldWake     *ShouldWakeCallback
	FormatDelivery *FormatDeliveryCallback

	ReviewTaskResult *ReviewTaskResultCallback
	SystemPrompt     *SystemPromptCallback
	SystemMetadata   *SystemMetadataCallback
	OnEvent          *[]EventCallback
}
    AgentCallbacksUpdate patches individual callbacks. Omitted pointers preserve
    fields. Supplied hook lists replace the list; an empty list clears it.
    A pointer to a nil single callback removes that callback.

type AgentParametersUpdate struct {
	DeleteOnTaskEnd    *bool
	SubagentLifetime   *work.Lifetime
	Model              *model.Model
	SystemPrompt       *string
	MaxModelCalls      *int
	MaxConcurrentTools *int
	ModelTimeout       *time.Duration
	ToolTimeout        *time.Duration
}
    AgentParametersUpdate supplies optional execution settings. Zero values use
    the same defaults as initial configuration; a supplied nil model is invalid.

type AgentSnapshot struct {
	ID           string
	SessionID    string
	ParentID     string // Empty for the root.
	Name         string
	Description  string
	Parameters   agentctx.AgentParameters
	Subagents    []agentctx.SubagentInfo
	Status       AgentStatus
	ActiveTaskID string
	TaskCount    int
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
type AgentTool interface {
	tool.Tool
	BindAgent(*Session) tool.Tool
}
    AgentTool binds a trusted tool to the invoking runtime agent before a turn.
    BindAgent must return an independent binding without mutating the shared
    recipe. The SDK retains the registered schema and execution policy.
    Such tools can use Session.Submit but must not wait for operations queued on
    their own active agent.

type AgentUpdate struct {
	// PreserveSubagentSelections retains live selections for surviving catalog names.
	// Explicit Capabilities entries take precedence.
	PreserveSubagentSelections bool
	Execution                  map[string]ToolExecutionUpdate
	Capabilities               CapabilityUpdate
	Policy                     *CapabilityPolicy
	Name                       *string
	Description                *string
	// OutputSchema preserves the schema when omitted and clears it when pointing
	// to a nil map. A nonnil map replaces the complete schema.
	OutputSchema *map[string]any
	Parameters   AgentParametersUpdate
	Callbacks    AgentCallbacksUpdate
	Tools        *[]tool.Tool
	Skills       *[]skill.Definition
	Subagents    *[]*Agent
}
    AgentUpdate patches configuration. Nil pointers preserve fields; supplied
    lists replace selections. Parameters and Callbacks merge individually.

type BackgroundCompletion struct {
	Kind string
	ID   string
	Text string
}
    BackgroundCompletion identifies retained work and its eventual output.
    Producers retain the result if Submit fails; admitting a notification does
    not own the work.

type BeforeDeliveryCallback func(DeliveryContext) error
    BeforeDeliveryCallback gates a reserved, nonempty delivery batch. An error
    retains the batch. Callbacks run outside state locks under the agent's
    delivery reservation; they must honor cancellation and not synchronously
    wait on their own agent or broker operations.

type BeforeModelCallback func(ctx ModelRequestContext) error
    BeforeModelCallback inspects the frozen request before generation.

type BeforeTaskCallback func(TaskContext) error
    BeforeTaskCallback validates an admitted task before its execution. An error
    fails the task; idle delivery may already have changed its history.

type BeforeToolCallback func(ToolCallContext) error
    BeforeToolCallback validates a prepared tool invocation before side effects.
    Errors become ordinary tool-error feedback; invalid calls never reach this
    hook.

type CapabilityPolicy struct{ Tools, Skills, Subagents NameRules }
    CapabilityPolicy limits the capabilities an agent may select. A session
    policy is an additional ceiling shared by every agent.

type CapabilityUpdate struct{ Tools, Skills, Subagents map[string]bool }
    CapabilityUpdate patches registered selections by name. Omitted names
    preserve selections; false disables without discarding the registered
    implementation.

type ConfigError struct{ Err error }

func (e *ConfigError) Error() string

func (e *ConfigError) Unwrap() error

type ConfigurationContext struct {
	context.Context
	Agent      *agentctx.Agent
	Definition Agent
	TaskID     string
	ModelCall  int
}
    ConfigurationContext supplies an owned baseline definition and turn
    identity. Model/tool implementations and captured application state remain
    shared.

func (c ConfigurationContext) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable provider client registry.

type ConfigureCallback func(ConfigurationContext) (AgentUpdate, error)
    ConfigureCallback resolves overrides for one turn without changing the
    baseline. It runs once before other turn callbacks, outside state locks.
    Replacing itself or task/delivery callbacks requires Session.Update,
    not an ephemeral turn patch.

type ContextEditCallback func(ctx ContextEditContext) error
    ContextEditCallback may change the working list while its editor is valid.

type ContextEditContext struct {
	context.Context
	Agent  *agentctx.Agent
	Editor *ContextEditor
}
    ContextEditContext carries the idle editing scope. Its Editor expires when
    the callback returns; its context is canceled by the caller or session
    shutdown.

func (c ContextEditContext) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable provider client registry.

type ContextEditError struct{ Err error }
    ContextEditError describes an unsupported or invalid list operation.

func (e *ContextEditError) Error() string
    Error returns immutable error.

func (e *ContextEditError) Unwrap() error
    Unwrap returns immutable unwrap.

type ContextEditor struct {
	// Has unexported fields.
}
    ContextEditor exposes ID-based operations during one scoped callback only.
    Operations take effect in order; earlier successful operations are not
    undone when a subsequent operation or the callback returns an error.
    Expiration releases the editor's references to its agent and editing
    context.

func (e *ContextEditor) AppendUser(text string) (id MessageID, err error)
    AppendUser appends user-role text and returns its stable identity.

func (e *ContextEditor) Get(id MessageID) (m ContextMessage, err error)
    Get returns an independent message snapshot.

func (e *ContextEditor) IDs() (ids []MessageID, err error)
    IDs returns message identities in current order.

func (e *ContextEditor) InsertUserBefore(anchor MessageID, text string) (id MessageID, err error)
    InsertUserBefore inserts user-role text immediately before an existing
    message.

func (e *ContextEditor) MessageCursor() (c *MessageCursor, err error)
    MessageCursor returns a backward snapshot cursor while the editor is valid.

func (e *ContextEditor) MoveBefore(id, anchor MessageID) error
    MoveBefore moves one existing message immediately before another.

func (e *ContextEditor) MoveToEnd(id MessageID) error
    MoveToEnd moves an existing message to the tail.

func (e *ContextEditor) MoveUnitBefore(id, anchor MessageID) error
    MoveUnitBefore moves a complete unit immediately before another unit.

func (e *ContextEditor) Remove(ids ...MessageID) error
    Remove removes exactly the specified messages, without repairing tool pairs.

func (e *ContextEditor) RemoveUnits(ids ...MessageID) error
    RemoveUnits removes complete units without changing the others' order.

func (e *ContextEditor) Replace(window ContextWindow) error
    Replace atomically installs a validated, owned window. Existing IDs must
    belong to this editor's current window; empty IDs receive new identities.
    The operation records one transcript mutation before modifying memory.
    Native replay remains immutable.

func (e *ContextEditor) Select(ids ...MessageID) error
    Select retains exactly these messages in the supplied order.

func (e *ContextEditor) SelectUnits(ids ...MessageID) error
    SelectUnits retains complete units in the supplied order.

func (e *ContextEditor) UnitCursor() (c *UnitCursor, err error)
    UnitCursor returns a backward snapshot cursor over complete exchanges.

func (e *ContextEditor) Window() (window ContextWindow, err error)
    Window returns an immutable snapshot of the editor's list, including edits
    made earlier in this callback. It rejects calls after the editing scope
    expires.

type ContextManagementContext struct {
	context.Context
	Agent               *agentctx.Agent
	TaskID              string
	ModelCall           int
	Request             *PreparedRequest
	Window              ContextWindow
	Editor              *ContextEditor
	RequestOnlyMessages model.List[model.Message]
	Previous            *ModelObservation
	// Has unexported fields.
}
    ContextManagementContext supplies immutable views and a scoped editor.
    Window contains retained history; RequestOnlyMessages follows it in Request.

func (c ContextManagementContext) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable provider client registry.

func (c ContextManagementContext) RecordUsage(usage model.Usage) error
    RecordUsage adds auxiliary usage and expires when the callback returns.

type ContextMessage struct {
	ID      MessageID
	Message model.Message
	// Kind labels application-generated entries. The SDK assigns no semantics
	// to it; ordinary user/model messages leave it empty.
	Kind string `json:",omitempty"`
}
    ContextMessage contains immutable message data and independently editable
    scalar metadata.

type ContextPreparation struct{ SystemNotices []string }
    ContextPreparation contains request-only notices.

type ContextUnit struct {
	ID MessageID
	// Has unexported fields.
}
    ContextUnit is an ordinary message or a complete assistant/tool batch.

func (u ContextUnit) Messages() model.List[ContextMessage]
    Messages returns this complete unit's immutable message sequence.

type ContextWindow struct {
	// Has unexported fields.
}
    ContextWindow is an immutable snapshot of conversation order and payloads.

func NewContextWindow(input ContextWindowInput) ContextWindow
    NewContextWindow freezes message order; message payloads are immutable.

func (w ContextWindow) All() iter.Seq2[int, ContextMessage]
    All iterates values in order.

func (w ContextWindow) At(i int) ContextMessage
    At returns the indexed immutable value.

func (w ContextWindow) Equal(other ContextWindow) bool
    Equal compares ordered identities, kinds, and immutable message payloads.

func (w ContextWindow) Input() ContextWindowInput
    Input returns independently editable message order.

func (w ContextWindow) Len() int
    Len returns the number of values.

func (w ContextWindow) MessageCursor() *MessageCursor
    MessageCursor constructs a backward cursor after the last message.

func (w ContextWindow) UnitCursor() (*UnitCursor, error)
    UnitCursor validates complete tool relationships and creates a backward
    cursor.

type ContextWindowInput struct{ Messages []ContextMessage }
    ContextWindowInput constructs an editable conversation order.

type DeliveryConfig struct {
	Limits            DeliveryLimits
	DisableIdleWakeup bool
}
    DeliveryConfig is copied at session construction and applies to all its
    agents. DisableIdleWakeup suppresses only broker-triggered idle tasks;
    active task boundaries, explicit starts, local submissions and completions
    remain enabled. Application-state changes alone do not trigger callbacks or
    scheduling.

type DeliveryContext struct {
	context.Context
	Agent    *agentctx.Agent
	TaskID   string
	Messages []messaging.Message
	Limits   DeliveryLimits
	Reason   DeliveryReason
}
    DeliveryContext contains independently owned metadata and message headers.
    Strings are immutable. Changing this snapshot cannot alter the selected
    batch, resolved limits, or another callback's snapshot. TaskID is empty
    outside a task.

func (c DeliveryContext) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable provider client registry.

type DeliveryDisposition string
    DeliveryDisposition describes how a reserved batch finished.

const (
	DeliveryDelivered           DeliveryDisposition = "delivered"
	DeliveryDeferredDisposition DeliveryDisposition = "deferred"
	DeliveryWakeSuppressed      DeliveryDisposition = "wake_suppressed"
	DeliveryFailed              DeliveryDisposition = "failed"
)
type DeliveryEvent struct {
	Reason DeliveryReason
	Count  int
	Bytes  int
}
    DeliveryEvent describes a body-free batch outcome. Bytes counts original
    bodies.

type DeliveryLimits struct {
	MaxMessages      int
	MaxBytes         int
	MaxRenderedBytes int
}
    DeliveryLimits bounds one broker batch. Zero fields select 32 messages,
    4 MiB of bodies, and 4 MiB of rendered text. These are independent of
    QueueLimits.

type DeliveryReason string
    DeliveryReason identifies the safe boundary that requested broker delivery.

const (
	ExplicitDelivery       DeliveryReason = "explicit"
	TaskStartDelivery      DeliveryReason = "task_start"
	UrgentBoundaryDelivery DeliveryReason = "urgent_boundary"
	CompletionDelivery     DeliveryReason = "completion"
	IdleWakeupDelivery     DeliveryReason = "idle_wakeup"
)
type DeliveryResultContext struct {
	DeliveryContext
	Disposition   DeliveryDisposition
	SavedMessages int
	Err           error
}
    DeliveryResultContext owns the selected batch and its final outcome.
    SavedMessages counts messages inserted into history, including when broker
    finalization subsequently fails. A failed finalization fences retries.

type Event struct {
	Delivery        *DeliveryEvent
	WorkID          string
	Reasoning       model.List[string]
	Metadata        model.Metadata
	Kind            EventKind
	ModelCall       int
	CallID          string
	ToolName        string
	Text            string
	Duration        time.Duration
	InputTokenCount model.TokenCount
	Usage           model.Usage
	Err             error
}
    Event contains diagnostic activity data. Identity belongs to EventContext.

type EventCallback func(ctx EventContext)
    EventCallback observes synchronous, serialized diagnostics, not
    committed-state notifications. Context follows the originating task, work,
    or scheduling operation; TaskID may be empty and final events are delivered
    even after cancellation.

type EventContext struct {
	context.Context
	Agent  *agentctx.Agent
	TaskID string
	Event  Event
}
    EventContext supplies an owned event payload and its execution identity.

func (c EventContext) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable provider client registry.

type EventKind string

const (
	TaskStart EventKind = "task_start"
	TaskEnd   EventKind = "task_end"
	// TurnEnd follows a started model call and its foreground tool results.
	TurnEnd           EventKind = "turn_end"
	ModelStart        EventKind = "model_start"
	ModelEnd          EventKind = "model_end"
	ToolStart         EventKind = "tool_start"
	ToolEnd           EventKind = "tool_end"
	SchedulingFailed  EventKind = "scheduling_failed"
	DeliveryCommitted EventKind = "delivery_committed"
	DeliveryDeferred  EventKind = "delivery_deferred"
	WakeSuppressed    EventKind = "wake_suppressed"
	WorkStart         EventKind = "work_start"
	WorkEnd           EventKind = "work_end"
)
type FormatDeliveryCallback func(DeliveryContext) (string, error)
    FormatDeliveryCallback renders the batch as one user-role history message.
    The result must be nonempty and fit the configured rendered-byte limit.

type ManageContextCallback func(ContextManagementContext) error
    ManageContextCallback edits history after request composition and before
    BeforeModel.

type MessageCursor struct {
	// Has unexported fields.
}
    MessageCursor traverses a fixed snapshot backward.

func (c *MessageCursor) Prev() (ContextMessage, bool)
    Prev returns the preceding message, or false at the beginning.

type MessageID string
    MessageID identifies a retained message independently of its position.

type ModelCallContext struct {
	context.Context
	Agent     *agentctx.Agent
	TaskID    string
	ModelCall int
	Editor    *ContextEditor
}
    ModelCallContext supplies the active editing scope and execution identity.

func (c ModelCallContext) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable provider client registry.

type ModelObservation struct {
	Model        model.Model
	Request      *PreparedRequest
	OutputTokens int64
}
    ModelObservation describes the last successful primary call with its frozen
    request.

type ModelRequestContext struct {
	context.Context
	Agent     *agentctx.Agent
	TaskID    string
	ModelCall int
	Request   *PreparedRequest
}
    ModelRequestContext identifies a frozen upcoming request.

func (c ModelRequestContext) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable provider client registry.

type ModelResultContext struct {
	ModelRequestContext
	Response model.Response
	Invoked  bool
	Err      error
}
    ModelResultContext contains an owned response. Invoked distinguishes a
    rejected request from a provider call. Opaque provider replay remains
    immutable and shared.

type NameRules struct {
	Allow *[]string
	Deny  []string
}
    NameRules bounds registered names. Nil Allow is unrestricted; an empty Allow
    permits nothing. Deny takes precedence. Rules are capability controls,
    not a sandbox.

type Operation struct {
	Message    *string
	Update     *AgentUpdate
	Completion *BackgroundCompletion
	Urgency    messaging.Urgency
	// NotifyOnError adds request-only feedback if an admitted update is rejected
	// at application. It is valid only with Update; the handle still reports error.
	NotifyOnError bool
}
    Operation supplies exactly one payload. Messages default to urgent;
    updates default to urgent. Urgent updates apply between complete turns.
    Completions always remain normal and wait for a completion boundary.

type OperationHandle struct {
	// Has unexported fields.
}
    OperationHandle resolves when an operation is applied, independently of
    model success. Wait contexts affect waiting only. Callbacks must not wait on
    queued work.

func (h *OperationHandle) Done() <-chan struct{}

func (h *OperationHandle) ID() OperationID
    ID returns the stable admission identity.

func (h *OperationHandle) Wait(ctx context.Context) (*Task, error)

type OperationID string
    OperationID identifies an admitted operation independently of history
    messages.

type PrepareContextCallback func(ctx ModelCallContext) (ContextPreparation, error)
    PrepareContextCallback edits the list before each model request.

type PreparedRequest struct {
	// Has unexported fields.
}
    PreparedRequest owns a frozen request and its request-specific
    measurement cache. Opaque provider replay remains immutable. Do not copy a
    PreparedRequest.

func NewPreparedRequest(m model.Model, req model.Request) (*PreparedRequest, error)
    NewPreparedRequest binds an immutable request to its model without invoking
    it.

func (p *PreparedRequest) CachedTokenCount() model.TokenCount
    CachedTokenCount reads the cache without performing network I/O.

func (p *PreparedRequest) Request() model.Request
    Request returns the immutable request view without copying payloads.

func (p *PreparedRequest) TokenCount(ctx context.Context) (model.TokenCount, error)
    TokenCount uses a cached measurement or shares one native counting attempt.
    The initiating caller controls the attempt; other contexts control waiting
    only.

type PromptContext struct {
	context.Context
	Agent     *agentctx.Agent
	TaskID    string
	Messages  model.List[model.Message]
	ModelCall int // One-based index of the upcoming call within this task.
}
    PromptContext supplies independent configuration and immutable history
    views. Opaque provider replay data remains immutable and shared.

func (c PromptContext) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable provider client registry.

type ProviderError struct{ Err error }

func (e *ProviderError) Error() string

func (e *ProviderError) Unwrap() error

type QueueLimits struct {
	MaxPending int
	MaxBytes   int
	BatchSize  int
}
    QueueLimits bounds pending operations and each boundary batch. Zero fields
    use defaults: 256 pending operations, 4 MiB content, and 32 operations per
    batch. Bytes count message/completion text; configuration graphs retain
    their normal validation and ownership contracts and are bounded by operation
    count only.

type QueuedMessage struct {
	ID      OperationID
	Text    string
	Urgency messaging.Urgency
}
    QueuedMessage describes a pending local user message.

type ReviewTaskResultCallback func(TaskEndContext) (TaskEndDecision, error)
    ReviewTaskResultCallback reviews a candidate after pending work is drained.
    Errors fail the task. It may submit work but must not wait on queued
    operations.

type Session struct {
	// Has unexported fields.
}
    Session owns one conversation and belongs to exactly one session. Do not
    copy it.

func NewSession(backendCtx context.Context, root *Agent, cfg SessionConfig) (*Session, error)
    NewSession snapshots the root definition and session settings, then creates
    an idle session. It makes no model requests and returns no usable session on
    failure.

func (a *Session) Agent(id string) (*Session, bool)
    Agent looks up a retained session in this subtree.

func (a *Session) Agents() []AgentSnapshot
    Agents returns snapshots of this session and its retained descendants.

func (a *Session) Background() []work.Info
    Background returns owned snapshots of work directly invoked by this agent.

func (a *Session) Cancel()
    Cancel permanently closes admission for this subtree without waiting.

func (a *Session) Capabilities() CapabilityUpdate
    Capabilities returns independently owned effective selections, including
    false entries for registered capabilities that are disabled or forbidden.

func (a *Session) Clients() *model.ClientSet
    Clients returns the session agent's immutable provider client registry.

func (a *Session) Close(ctx context.Context) error
    Close permanently closes admission and joins shutdown of this subtree.
    It retains conversations and task records. Closing the root also releases
    shared runtime resources; closing a child leaves its parent and siblings
    alive. The context limits waiting only; cleanup continues after a timeout.

func (a *Session) Closed() bool
    Closed reports whether this session has closed admission.

func (a *Session) ContextWindow() ContextWindow
    ContextWindow returns an immutable snapshot of conversation order and
    payloads.

func (a *Session) Definition() *Agent
    Definition returns an independently owned reusable recipe, including
    registered disabled capabilities and effective selections, preserving
    cycles. Mutating the returned recipe does not reconfigure this agent.

func (a *Session) Delete(ctx context.Context) error
    Delete permanently removes this agent and its descendants, including their
    conversations and transcript files. Workspace artifacts and issued result
    handles are preserved. The context limits waiting only; deletion continues
    after a timeout. Repeated calls join the same cleanup. Do not call Delete
    synchronously from a callback or tool belonging to the deleted subtree.

func (a *Session) DeleteQueue(ctx context.Context, queue messaging.QueueID, opts messaging.DeleteOptions) error
    DeleteQueue uses agent authorization, which defaults to the original owner's
    registration. Unread messages require explicit Discard; inboxes cannot be
    deleted.

func (a *Session) DeliverPending(ctx context.Context) (int, error)
    DeliverPending commits one bounded broker batch to history without running
    a model. It requires an idle, valid, nonstopped agent and honors delivery
    callbacks, but bypasses idle wake policy. Zero means empty or deferred.
    Count reports saved messages even if broker finalization then fails; that
    error fences the agent against retry. Independent new arrivals may still
    trigger enabled wakeups.

func (a *Session) Description() string
    Description returns the currently configured baseline delegation
    description.

func (a *Session) Done() <-chan struct{}
    Done closes once subtree shutdown completes.

func (a *Session) EditContext(ctx context.Context, edit ContextEditCallback) error
    EditContext reserves idle editing. It does not roll back successful
    operations.

func (a *Session) EffectiveDefinition() *Agent
    EffectiveDefinition returns only enabled capabilities for inspection.
    Use Definition when a reusable recipe is required.

func (a *Session) Files() *workspace.FS
    Files borrows the shared runtime filesystem. Do not close it.

func (a *Session) History() model.List[model.Message]
    History returns an immutable snapshot of the current working conversation.

func (a *Session) ID() string
    ID returns the immutable readable identity of this runtime instance.

func (a *Session) Inbox() messaging.QueueID
    Inbox returns this agent's broker routing identity, or empty when unbound.

func (a *Session) Name() string
    Name returns the currently configured baseline name.

func (a *Session) NewID(ctx context.Context, prefix string) (string, error)
    NewID allocates an identity within the shared runtime.

func (a *Session) Observe(ctx context.Context) (*Subscription, error)
    Observe registers coalesced state invalidations until the caller or this
    session closes. Shared runtime changes may cause extra notifications;
    read this session's scoped snapshots.

func (a *Session) Parameters() agentctx.AgentParameters
    Parameters returns resolved baseline settings. A turn may override them
    through Configure. The model implementation remains shared.

func (a *Session) PeekMessages(ctx context.Context, opts messaging.ReadOptions) ([]messaging.Message, error)
    PeekMessages inspects this agent's inbox without draining it. Count and body
    byte budgets must be positive and no greater than session delivery limits.
    Like broker Peek, it does not wait, even when opts.Wait is true.

func (a *Session) Publish(ctx context.Context, to messaging.QueueID, out messaging.Outgoing) (messaging.Receipt, error)
    Publish admits a message using this agent's identity, not a caller-supplied
    sender. Its receipt confirms admission, not recipient processing.

func (a *Session) QueuedMessages() []QueuedMessage
    QueuedMessages returns owned snapshots in effective delivery order.

func (a *Session) Queues(ctx context.Context) ([]messaging.QueueInfo, error)
    Queues lists named channels visible through this agent's authorization
    policy.

func (a *Session) SetWorkLimits(l WorkLimits) error
    SetWorkLimits changes the shared runtime work limits.

func (a *Session) Snapshot() AgentSnapshot

func (a *Session) Spawn(requests ...SpawnRequest) ([]*Session, error)
    Spawn prepares independent child conversations without starting model work.
    It snapshots the named recipes and stores each initial instruction. Start
    on this session later starts prepared descendants. Results preserve request
    order; invalid requests and initialization failures publish no partial
    child batch. The parent must be idle, healthy, and open; empty batches are
    invalid.

func (a *Session) Start(message string) error
    Start admits an assignment and recursively starts never-started,
    prepared children. Children run concurrently; this session waits for every
    participating child before its first model call. Completed children are
    not restarted. A direct child start requires its parent to have started;
    otherwise it returns ErrParentNotStarted. Busy, failed, or closed sessions
    reject admission without starting work.

func (a *Session) StartTool(name string, args json.RawMessage) (*ToolRun, error)
    StartTool admits a registered background-capable tool with business
    arguments. It does not append a model tool call; completion is delivered to
    this agent.

func (a *Session) Subagents() []agentctx.SubagentInfo
    Subagents returns independently owned direct-child metadata in declaration
    order. Definitions are not runtime instances, and recursive edges are not
    expanded.

func (a *Session) Submit(ctx context.Context, op Operation) (*OperationHandle, error)
    Submit admits owned work without waiting for an eligible boundary.
    Admission context cancellation does not retract accepted work. Overflow
    returns ErrFull. Stopped agents accept configuration without resuming;
    other work returns ErrAgentStopped until an explicit Start.

func (a *Session) Subscribe(ctx context.Context, name string, opts messaging.ChannelOptions) (messaging.QueueID, error)
    Subscribe joins a named channel, creating it under the broker's ordinary
    authorization, ownership and capacity rules when it does not exist.

func (a *Session) Tasks() []*Task
    Tasks returns retained handles in admission order, including the active
    task.

func (a *Session) Unsubscribe(ctx context.Context, queue messaging.QueueID) error
    Unsubscribe leaves a channel and discards this member's unread copies.
    It waits for affected saves; cancellation preserves membership until commit.

func (a *Session) Update(ctx context.Context, patch AgentUpdate) (*OperationHandle, error)
    Update queues a baseline patch for the next safe turn boundary. The returned
    handle reports application; callers may separately wait for its consuming
    task.

func (a *Session) Wait(ctx context.Context) (TaskResult, error)
    Wait waits for current subtree work, completion delivery, and summaries
    to settle. It returns this session's latest retained assignment result,
    or ErrNotStarted if no assignment has started. Canceling ctx stops only
    this waiter and returns no partial result. Repeated waits retain the outcome
    until new work completes.

func (a *Session) WaitClosed(ctx context.Context) error
    WaitClosed waits for shutdown and retained cleanup errors without canceling
    work. Its context limits this waiter only. Done closes at the same shutdown
    boundary.

func (a *Session) WaitIdle(ctx context.Context) error
    WaitIdle waits for current tasks, tools, and deliverable subtree operations.

func (a *Session) Work(id string) (work.Handle, bool)
    Work looks up retained work belonging to this subtree.

func (a *Session) WorkingDir() string
    WorkingDir returns the shared runtime working directory.

type SessionConfig struct {
	Policy        CapabilityPolicy
	WorkingDir    string // sessionRuntime directory; empty resolves to the process working directory.
	TranscriptDir string
	QueueLimits   QueueLimits
	Messaging     messaging.Broker
	Delivery      DeliveryConfig
	WorkLimits    WorkLimits
}
    SessionConfig holds session-wide settings. Limits are per agent, not shared
    caps.

type ShouldDeliverCallback func(DeliveryContext) (bool, error)
    ShouldDeliverCallback decides whether a reserved batch may enter history.
    False retains the complete batch without reporting an SDK failure.

type ShouldWakeCallback func(DeliveryContext) (bool, error)
    ShouldWakeCallback decides whether inbox work may wake an idle agent.
    It does not apply to active-task delivery or explicit DeliverPending calls.

type SpawnOptions struct{ Lifetime work.Lifetime }
    SpawnOptions selects the lifetime of the child's initial task.

type SpawnRequest struct {
	Name        string
	Instruction string
}
    SpawnRequest selects a declared child recipe and stores its initial
    assignment.

type Subscription struct {
	Changed <-chan struct{}

	// Has unexported fields.
}
    Subscription coalesces committed state invalidations. Register before
    reading snapshots; notifications carry neither replay nor transactional
    guarantees.

func (sub *Subscription) Close()
    Close unregisters this subscription. It is safe to call more than once.

type SystemMetadataCallback func(ctx PromptContext) (string, error)
    SystemMetadataCallback computes environment metadata before each model call.
    Its output is the verbatim content of the system-metadata section.

type SystemPromptCallback func(ctx PromptContext) (string, error)
    SystemPromptCallback computes behavioral guidance before each model call.
    Its output is the verbatim content of the system-prompt section.

func StaticSystemPrompt(text string) SystemPromptCallback
    StaticSystemPrompt adapts fixed guidance to the prompt callback contract.

type Task struct {
	// Has unexported fields.
}
    Task is a series of turns ending when queues are empty and completion is
    allowed, or when execution fails or is canceled. A turn is one LLM call,
    its output, and its complete requested tool batch. Task retains its outcome
    independently of subsequent tasks. Cancel requests stopping; Done/Wait
    establish that execution has fully stopped. Do not copy a Task.

func (r *Task) AgentID() string

func (r *Task) Cancel()

func (r *Task) Done() <-chan struct{}

func (r *Task) ID() string

func (r *Task) SessionID() string
    SessionID identifies the shared root runtime, including for child
    assignments. AgentID identifies the particular conversation that executed
    this task.

func (r *Task) Snapshot() work.Info
    Snapshot returns background identity and retained execution status.

func (r *Task) Status() TaskStatus

func (r *Task) Wait(ctx context.Context) (TaskResult, error)
    Wait includes work consumed at text or structured completion boundaries.
    Wait cancellation affects only this waiter. Repeated waits return the
    retained result. On wait cancellation, no partial result is published.

type TaskContext struct {
	context.Context
	Agent  *agentctx.Agent
	TaskID string
}
    TaskContext identifies a task with an owned agent snapshot.

func (c TaskContext) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable provider client registry.

type TaskEndContext struct {
	context.Context
	Agent    *agentctx.Agent
	TaskID   string
	Messages model.List[model.Message]
	Result   TaskResult
}
    TaskEndContext supplies owned agent/result snapshots and immutable history.
    Agent reflects the effective configuration that produced the candidate
    response. Result includes accumulated task statistics. Opaque provider
    replay is immutable and shared; editable construction inputs do not change
    runtime state.

func (c TaskEndContext) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable provider client registry.

type TaskEndDecision struct {
	Continue bool
	Feedback string
}
    TaskEndDecision permits completion by default. Continue requests another
    turn; Feedback then supplies optional request-only guidance, including empty
    text.

type TaskResult struct {
	Output     json.RawMessage  `json:"output,omitempty"`
	Text       string           `json:"text"`
	Usage      model.Usage      `json:"usage"`
	ModelCalls int              `json:"model_calls"`
	ToolCalls  int              `json:"tool_calls"`
	StopReason model.StopReason `json:"stop_reason,omitempty"`
}
    TaskResult contains the accepted answer and accumulated task statistics.
    Output is validated JSON for structured agents and nil otherwise.
    Text contains the same JSON in structured mode. Failed tasks publish neither
    answer field.

type TaskResultContext struct {
	TaskContext
	Result TaskResult
	Status TaskStatus
	Err    error
}
    TaskResultContext carries an owned result and its final classification.
    Err is the operation error; use Context.Err() for callback cancellation.

type TaskStatus string

const (
	TaskRunning   TaskStatus = "running"
	TaskCompleted TaskStatus = "completed"
	TaskCanceled  TaskStatus = "canceled"
	TaskFailed    TaskStatus = "failed"
)
type ToolCallContext struct {
	context.Context
	Agent     *agentctx.Agent
	TaskID    string
	CallID    string
	ToolName  string
	WorkID    string
	Arguments json.RawMessage
}
    ToolCallContext contains owned business arguments and invocation identity.
    WorkID is empty for foreground calls; TaskID is empty outside a task.

func (c ToolCallContext) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable provider client registry.

type ToolExecutionUpdate struct {
	Mode     *tool.ExecutionMode
	Lifetime *work.Lifetime
	Timeout  *time.Duration
}
    ToolExecutionUpdate patches one registered tool's scheduling policy.
    Omitted fields preserve the current policy, including for disabled tools.

type ToolResultContext struct {
	ToolCallContext
	Result  json.RawMessage
	Invoked bool
	Err     error
}
    ToolResultContext carries owned output and the normalized execution error.
    Invoked is false when policy or cancellation prevented execution.

type ToolRun struct {
	// Has unexported fields.
}
    ToolRun retains a background tool's outcome. Wait deadlines affect waiting
    only.

func (r *ToolRun) Cancel()

func (r *ToolRun) Done() <-chan struct{}

func (r *ToolRun) ID() string

func (r *ToolRun) Snapshot() work.Info

func (r *ToolRun) Status() work.Status

func (r *ToolRun) Wait(ctx context.Context) (json.RawMessage, error)

type UnitCursor struct {
	// Has unexported fields.
}
    UnitCursor traverses complete units in a fixed snapshot backward.

func (c *UnitCursor) Prev() (ContextUnit, bool)
    Prev returns the preceding complete unit, or false at the beginning.

type WorkLimits struct {
	MaxBackgroundTools int
	MaxSubagentTasks   int
}
    WorkLimits bounds simultaneous background tools and subagent tasks.
    Zero fields select four tools and sixteen subagent tasks. Completed work is
    retained.
```
