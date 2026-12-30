package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/work"
	"slices"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// AgentCallbacks lists optional behavior. A nil prompt callback uses static
// guidance; nil decisions allow progress. Other nil hooks
// do nothing. Hook lists run in declaration order; nil entries are invalid.
// Before hooks stop at the first error; After hooks observe and cannot alter outcomes.
// Definitions and updates snapshot lists; captured application state stays shared.
// Callbacks run outside state locks and must honor cancellation and not panic.
// Tool hooks may overlap. Shared captures
// require synchronization; never wait for work that depends on this hook returning.
type AgentCallbacks struct {
	ReloadConfig     ReloadConfigCallback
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
}

func (c AgentCallbacks) clone() AgentCallbacks {
	c.BeforeModel = slices.Clone(c.BeforeModel)
	c.AfterModel = slices.Clone(c.AfterModel)
	c.BeforeTask = slices.Clone(c.BeforeTask)
	c.AfterTask = slices.Clone(c.AfterTask)
	c.BeforeTool = slices.Clone(c.BeforeTool)
	c.AfterTool = slices.Clone(c.AfterTool)
	c.BeforeDelivery = slices.Clone(c.BeforeDelivery)
	c.AfterDelivery = slices.Clone(c.AfterDelivery)
	return c
}

func (c AgentCallbacks) validate() error {
	for i, hook := range c.BeforeModel {
		if hook == nil {
			return fmt.Errorf("BeforeModel hook %d is nil", i)
		}
	}
	for i, hook := range c.AfterModel {
		if hook == nil {
			return fmt.Errorf("AfterModel hook %d is nil", i)
		}
	}
	for i, hook := range c.BeforeTask {
		if hook == nil {
			return fmt.Errorf("BeforeTask hook %d is nil", i)
		}
	}
	for i, hook := range c.AfterTask {
		if hook == nil {
			return fmt.Errorf("AfterTask hook %d is nil", i)
		}
	}
	for i, hook := range c.BeforeTool {
		if hook == nil {
			return fmt.Errorf("BeforeTool hook %d is nil", i)
		}
	}
	for i, hook := range c.AfterTool {
		if hook == nil {
			return fmt.Errorf("AfterTool hook %d is nil", i)
		}
	}
	for i, hook := range c.BeforeDelivery {
		if hook == nil {
			return fmt.Errorf("BeforeDelivery hook %d is nil", i)
		}
	}
	for i, hook := range c.AfterDelivery {
		if hook == nil {
			return fmt.Errorf("AfterDelivery hook %d is nil", i)
		}
	}
	return nil
}

// ReloadConfigCallback prepares a replacement patch for the invoking agent.
// It receives an owned snapshot and runs outside runtime locks.
type ReloadConfigCallback func(context.Context, *Agent) (AgentUpdate, error)

// ConfigureCallback resolves overrides for one turn without changing the baseline.
// It runs once before other turn callbacks, outside state locks. Replacing itself
// or task/delivery callbacks requires Session.Update, not an ephemeral turn patch.
type ConfigureCallback func(ConfigurationContext) (AgentUpdate, error)

// ConfigurationContext supplies an owned baseline definition and turn identity.
// Model/tool implementations and captured application state remain shared.
type ConfigurationContext struct {
	context.Context
	Agent      *agentctx.Agent
	Definition Agent
	TaskID     string
	ModelCall  int
}

// Clients returns the invoking agent's immutable provider client registry.
func (c ConfigurationContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// PrepareContextCallback edits the list before each model request.
type PrepareContextCallback func(ctx ModelCallContext) (ContextPreparation, error)

// ContextPreparation contains request-only notices.
type ContextPreparation struct{ SystemNotices []string }

// ModelCallContext supplies the active editing scope and execution identity.
type ModelCallContext struct {
	context.Context
	Agent     *agentctx.Agent
	TaskID    string
	ModelCall int
	Editor    *ContextEditor
}

// Clients returns the invoking agent's immutable provider client registry.
func (c ModelCallContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// ManageContextCallback edits history after request composition and before BeforeModel.
type ManageContextCallback func(ContextManagementContext) error

// ModelObservation describes the last successful primary call with its frozen request.
type ModelObservation struct {
	Model        model.Model
	Request      *model.PreparedRequest
	OutputTokens int64
}

// ContextManagementContext supplies immutable views and a scoped editor.
// Window contains retained history; RequestOnlyMessages follows it in Request.
type ContextManagementContext struct {
	context.Context
	Agent               *agentctx.Agent
	TaskID              string
	ModelCall           int
	Request             *model.PreparedRequest
	Window              ContextWindow
	Editor              *ContextEditor
	RequestOnlyMessages model.List[model.Message]
	Previous            *ModelObservation
	recordUsage         func(model.Usage) error
	baseSystemPrompt    string
	prepareWindow       func(ContextWindow) (*model.PreparedRequest, error)
	currentToolExposure func(ToolExposure) bool
}

// CurrentToolExposure reports whether the registration that exposed a schema is
// still authorized. The selected adapter projects the current schema.
func (c ContextManagementContext) CurrentToolExposure(exposure ToolExposure) bool {
	return c.currentToolExposure != nil && c.currentToolExposure(exposure)
}

// BaseSystemPrompt returns authored guidance and cwd without the runtime baseline.
func (c ContextManagementContext) BaseSystemPrompt() string { return c.baseSystemPrompt }

// PrepareWindow projects a replacement with the current model, tools, and notices.
func (c ContextManagementContext) PrepareWindow(window ContextWindow) (*model.PreparedRequest, error) {
	if c.prepareWindow == nil {
		return nil, ErrEditorExpired
	}
	return c.prepareWindow(window)
}

// RecordUsage adds auxiliary usage and expires when the callback returns.
func (c ContextManagementContext) RecordUsage(usage model.Usage) error {
	if c.recordUsage == nil {
		return ErrEditorExpired
	}
	return c.recordUsage(usage)
}

// Clients returns the invoking agent's immutable provider client registry.
func (c ContextManagementContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// BeforeModelCallback inspects the frozen request before generation.
type BeforeModelCallback func(ctx ModelRequestContext) error

// ModelRequestContext identifies a frozen upcoming request.
type ModelRequestContext struct {
	context.Context
	Agent     *agentctx.Agent
	TaskID    string
	ModelCall int
	Request   *model.PreparedRequest
}

// Clients returns the invoking agent's immutable provider client registry.
func (c ModelRequestContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// AfterModelCallback observes a primary model attempt, including a BeforeModel
// rejection. It does not observe auxiliary calls made by application callbacks.
type AfterModelCallback func(ModelResultContext)

// ModelResultContext contains an owned response. Invoked distinguishes a rejected
// request from a provider call. Opaque provider replay remains immutable and shared.
type ModelResultContext struct {
	ModelRequestContext
	Response model.Response
	Invoked  bool
	Err      error
}

// BeforeTaskCallback validates an admitted task before its execution. An error
// fails the task; idle delivery may already have changed its history.
type BeforeTaskCallback func(TaskContext) error

// AfterTaskCallback observes the frozen terminal outcome before Wait completes.
// It runs even after cancellation and cannot change the outcome.
type AfterTaskCallback func(TaskResultContext)

// TaskContext identifies a task with an owned agent snapshot.
type TaskContext struct {
	context.Context
	Agent  *agentctx.Agent
	TaskID string
}

// Clients returns the invoking agent's immutable provider client registry.
func (c TaskContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// TaskResultContext carries an owned result and its final classification.
// Err is the operation error; use Context.Err() for callback cancellation.
type TaskResultContext struct {
	TaskContext
	Result TaskResult
	Status work.Status
	Err    error
}

// BeforeToolCallback validates a prepared tool invocation before side effects.
// Errors become ordinary tool-error feedback; invalid calls never reach this hook.
type BeforeToolCallback func(ToolCallContext) error

// AfterToolCallback observes actual execution, including background completion.
// It runs before the result is published and may overlap other tool callbacks.
type AfterToolCallback func(ToolResultContext)

// ToolCallContext contains owned business arguments and invocation identity.
// WorkID is empty for foreground calls; TaskID is empty outside a task.
type ToolCallContext struct {
	context.Context
	Agent     *agentctx.Agent
	TaskID    string
	CallID    string
	ToolName  string
	WorkID    string
	Arguments json.RawMessage
}

// Clients returns the invoking agent's immutable provider client registry.
func (c ToolCallContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// ToolResultContext carries owned output and the normalized execution error.
// Invoked is false when policy or cancellation prevented execution.
type ToolResultContext struct {
	ToolCallContext
	Result  tool.Result
	Invoked bool
	Err     error
}

// BeforeDeliveryCallback gates a reserved, nonempty delivery batch. An error
// retains the batch. Callbacks run outside state locks under the agent's delivery
// reservation; they must honor cancellation and not synchronously wait on their
// own agent or broker operations.
type BeforeDeliveryCallback func(DeliveryContext) error

// AfterDeliveryCallback observes the final outcome of one reserved batch, even
// when a gate rejects it or cancellation interrupts delivery. It completes before
// the agent reservation is released and cannot change the recorded outcome.
type AfterDeliveryCallback func(DeliveryResultContext)

// ShouldDeliverCallback decides whether a reserved batch may enter history.
// False retains the complete batch without reporting an SDK failure.
type ShouldDeliverCallback func(DeliveryContext) (bool, error)

// ShouldWakeCallback decides whether inbox work may wake an idle agent. It does
// not apply to active-task delivery or explicit DeliverPending calls.
type ShouldWakeCallback func(DeliveryContext) (bool, error)

// FormatDeliveryCallback renders the batch as one user-role history message.
// The result must be nonempty and fit the configured rendered-byte limit.
type FormatDeliveryCallback func(DeliveryContext) (string, error)

// DeliveryContext contains independently owned metadata and message headers.
// Strings are immutable. Changing this snapshot cannot alter the selected batch,
// resolved limits, or another callback's snapshot. TaskID is empty outside a task.
type DeliveryContext struct {
	context.Context
	Agent    *agentctx.Agent
	TaskID   string
	Messages []messaging.Message
	Limits   DeliveryLimits
	Reason   DeliveryReason
}

// Clients returns the invoking agent's immutable provider client registry.
func (c DeliveryContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// DeliveryResultContext owns the selected batch and its final outcome.
// SavedMessages counts messages inserted into history, including when broker
// finalization subsequently fails. A failed finalization fences retries.
type DeliveryResultContext struct {
	DeliveryContext
	Disposition   DeliveryDisposition
	SavedMessages int
	Err           error
}

// ReviewTaskResultCallback reviews a candidate after pending work is drained.
// Errors fail the task. It may submit work but must not wait on queued operations.
type ReviewTaskResultCallback func(TaskEndContext) (TaskEndDecision, error)

// TaskEndDecision permits completion by default. Continue requests another turn;
// Feedback supplies guidance scoped to the next response of that task.
type TaskEndDecision struct {
	Continue bool
	Feedback string
}

// TaskEndContext supplies owned agent/result snapshots and immutable history.
// Agent reflects the effective configuration that produced the candidate response.
// Result includes accumulated task statistics. Opaque provider replay is immutable
// and shared; editable construction inputs do not change runtime state.
type TaskEndContext struct {
	context.Context
	Agent    *agentctx.Agent
	TaskID   string
	Messages model.List[model.Message]
	Result   TaskResult
}

// Clients returns the invoking agent's immutable provider client registry.
func (c TaskEndContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// SystemPromptCallback computes behavioral guidance before each model call.
// Its output is the verbatim content of the system-prompt section.
type SystemPromptCallback func(ctx PromptContext) (string, error)

// PromptContext supplies independent configuration and immutable history views.
// Opaque provider replay data remains immutable and shared.
type PromptContext struct {
	context.Context
	Agent     *agentctx.Agent
	TaskID    string
	Messages  model.List[model.Message]
	ModelCall int // One-based index of the upcoming call within this task.
}

// Clients returns the invoking agent's immutable provider client registry.
func (c PromptContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// StaticSystemPrompt adapts fixed guidance to the prompt callback contract.
func StaticSystemPrompt(text string) SystemPromptCallback {
	return func(PromptContext) (string, error) { return text, nil }
}

// ContextEditCallback may change the working list while its editor is valid.
type ContextEditCallback func(ctx ContextEditContext) error

// ContextEditContext carries the idle editing scope. Its Editor expires when the
// callback returns; its context is canceled by the caller or session shutdown.
type ContextEditContext struct {
	context.Context
	Agent  *agentctx.Agent
	Editor *ContextEditor
}

// Clients returns the invoking agent's immutable provider client registry.
func (c ContextEditContext) Clients() *model.ClientSet { return c.Agent.Clients() }
