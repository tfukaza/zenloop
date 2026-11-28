// Package sdk provides a small, headless agent loop. The core imports no vendor SDKs.
package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"io/fs"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// AgentCallbacks lists optional behavior. Nil prompt/metadata callbacks select
// their static/default guidance; nil decisions allow progress. Other nil hooks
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
	SystemMetadata   SystemMetadataCallback
}

// Agent is a reusable recipe. Assemble it before session construction.
// NewSession validates and snapshots the reachable definition graph, including
// cycles and shared references. Do not mutate definitions during construction.
// Use Update to reconfigure a runtime agent; edits to source recipes have no effect.
// Model and tool implementations and callback captures remain application-owned
// and shared.
type Agent struct {
	discoveryAgent *Session
	// Clients is an immutable registry; nil children inherit their parent registry.
	Clients *model.ClientSet `json:"-"`

	Policy       CapabilityPolicy
	Capabilities CapabilityUpdate
	Name         string
	Description  string
	// CatalogKey is an opaque content identity assigned by a catalog loader.
	// Empty identifies a host-owned recipe that catalog refresh must preserve.
	CatalogKey string
	// SourcePath names the trusted on-disk source of this definition.
	SourcePath string
	// SourceTarget is the canonical file recorded by the trusted loader.
	SourceTarget string
	// HostInputs names additional trusted definition inputs reserved from tools.
	HostInputs []string
	// CheckpointBinding is the host's owned, credential-free declarative recipe.
	CheckpointBinding json.RawMessage
	// OutputSchema requires completion through submit_result. Nil selects text
	// output; nonnil schemas must have an object root. Construction snapshots it.
	OutputSchema map[string]any
	Parameters   agentctx.AgentParameters
	Tools        []tool.Tool
	// DeferredTools registers permitted tools whose schemas require load_tools.
	DeferredTools []tool.Tool
	// Docs supplies immutable documentation files merged with the host-selected documentation root.
	Docs      fs.FS
	Skills    []skill.Definition
	Callbacks AgentCallbacks
	Subagents []*Agent
}

// Session owns one conversation and belongs to exactly one session. Do not copy it.
type Session struct {
	fileViewMu          sync.Mutex
	fileView            *workspace.FS
	fileResourceVersion uint64
	// Identity and lifetime are established before the agent is published.
	span               *tracing.Span
	session            *sessionRuntime
	started            bool
	initialInstruction string
	closed             bool
	closeOnce          sync.Once
	doneOnce           sync.Once
	closeDone          chan struct{}
	closeErr           error
	subtreeCleanupErr  error
	barrier            []*Task
	id                 string
	parentID           string
	forked             bool
	forkRootBinding    bool
	ctx                context.Context
	cancel             context.CancelFunc
	workers            sync.WaitGroup

	invoked []work.Handle // Guarded by session.mu.

	// mu protects runtime state. Graph/admission changes acquire session.mu first.
	mu sync.Mutex
	*preparedDefinition
	turnBase        *preparedDefinition
	turnPrepared    *preparedDefinition
	loadedTools     map[string]bool
	pendingLoads    map[string]bool
	inbox           messaging.Agent
	inboxVersion    uint64
	awaitAssignment bool
	inboxChecked    uint64
	active          *Task
	tasks           []*Task
	failed          bool
	suppressResume  bool
	scheduling      bool
	continuation    bool

	history      messageList
	idleSince    time.Time
	sleeping     bool
	waking       *wakeAttempt
	residencyErr error
	observation  *ModelObservation
	editing      chan struct{}
	transcript   *transcriptLog

	pending       []pendingOperation
	pendingBytes  int
	completions   []completion
	updateNotices []string

	deleting       bool
	deleted        chan struct{}
	deleteErr      error
	deleteChildren []*Session
}

func newAgent(s *sessionRuntime, setup *Agent, id string) (*Session, error) {
	definition, err := prepareDefinitionsWithPolicy(s.ctx, setup, s.policy)
	if err != nil {
		return nil, &ConfigError{err}
	}
	if id == "" {
		id, err = s.NewID(s.ctx, agentIDPrefix(definition.name))
		if err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithCancel(s.ctx)
	a := &Session{preparedDefinition: definition, session: s, id: id, ctx: ctx, cancel: cancel}
	definition.resources, err = a.resourceCatalog(ctx, definition)
	if err != nil {
		cancel()
		return nil, err
	}
	s.reserveDefinitionPaths(definition)
	return a, nil
}

// ID returns the immutable readable identity of this runtime instance.
func (a *Session) ID() string { return a.id }

// Name returns the currently configured baseline name.
func (a *Session) Name() string { return a.configuration().name }

// Description returns the currently configured baseline delegation description.
func (a *Session) Description() string { return a.configuration().description }

// Parameters returns resolved baseline settings. A turn may override them through
// Configure. The model implementation remains shared.
func (a *Session) Parameters() agentctx.AgentParameters { return a.configuration().parameters }

// Subagents returns independently owned direct-child metadata in declaration
// order. Definitions are not runtime instances, and recursive edges are not expanded.
func (a *Session) Subagents() []agentctx.SubagentInfo { return subagentInfos(a.configuration()) }
func subagentInfos(d *preparedDefinition) []agentctx.SubagentInfo {
	if len(d.subagents) == 0 {
		return nil
	}
	infos := make([]agentctx.SubagentInfo, len(d.subagents))
	for i, child := range d.subagents {
		infos[i] = agentctx.SubagentInfo{Name: child.name, Description: child.description}
	}
	return infos
}

// History returns an immutable snapshot of the current working conversation.
func (a *Session) History() model.List[model.Message] {
	a.mu.Lock()
	if !a.sleeping {
		messages := a.history.messages()
		a.mu.Unlock()
		return model.NewList(messages)
	}
	a.mu.Unlock()
	window := a.ContextWindow()
	messages := make([]model.Message, 0, len(window.messages))
	for _, entry := range window.messages {
		messages = append(messages, entry.Message)
	}
	return model.NewList(messages)
}

func (a *Session) requestHistory() []model.Message {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.history.messages()
}

// Tasks returns retained handles in admission order, including the active task.
func (a *Session) Tasks() []*Task {
	s := a.session
	s.mu.Lock()
	defer s.mu.Unlock()
	var tasks []*Task
	for _, task := range s.tasks {
		for _, id := range task.ancestors {
			if id == a.id {
				tasks = append(tasks, task)
				break
			}
		}
	}
	return tasks
}

// diagnosticEvent carries body-free runtime diagnostics for native processors.
type diagnosticEvent struct {
	Stage    string
	Delivery *deliveryEvent
	WorkID   string

	Kind      string
	ModelCall int
	CallID    string
	ToolName  string

	Duration        time.Duration
	InputTokenCount model.TokenCount
	Usage           model.Usage
	Err             error
}

// TaskResult contains the accepted answer and accumulated task statistics.
// Output is validated JSON for structured agents and nil otherwise. Text contains
// the same JSON in structured mode. Failed tasks publish neither answer field.
type TaskResult struct {
	Output     json.RawMessage  `json:"output,omitempty"`
	Text       string           `json:"text"`
	Usage      model.Usage      `json:"usage"`
	ModelCalls int              `json:"model_calls"`
	ToolCalls  int              `json:"tool_calls"`
	StopReason model.StopReason `json:"stop_reason,omitempty"`
}

func (a *Session) execute(ctx context.Context, task *Task) (result TaskResult, taskErr error) {
	definition := a.configuration()

	emit := func(e diagnosticEvent) { a.emitWorkEvent(ctx, task.id, e) }
	var turnPending bool
	var turnEvent diagnosticEvent
	var turnStarted time.Time
	endTurn := func(err error) {
		if !turnPending {
			return
		}
		turnPending = false
		turnEvent.Duration = time.Since(turnStarted)
		turnEvent.Err = err
		if turnEvent.Err == nil {
			turnEvent.Err = ctx.Err()
		}
		a.emitWorkEvent(ctx, task.id, turnEvent)
	}
	defer func() { endTurn(taskErr) }()
	a.mu.Lock()
	continuation := a.continuation
	a.continuation = false
	a.mu.Unlock()
	applied, err := a.taskBoundary(ctx, task, true, TaskStartDelivery)
	if err != nil {
		return result, err
	}
	if !applied && !continuation {
		return result, nil
	}
	var continuationText *string
	var toolBoundary bool
	for {
		if toolBoundary {
			if _, err := a.taskBoundary(ctx, task, false, UrgentBoundaryDelivery); err != nil {
				return result, err
			}
			toolBoundary = false
		}
		next, err := a.configureTurn(ctx, task, result.ModelCalls+1)
		if err != nil {
			return result, err
		}
		preparedDefinition, prepareErr := a.turnDefinition(next)
		if prepareErr != nil {
			return result, prepareErr
		}
		definition = preparedDefinition
		task.deleteOnEnd = definition.parameters.DeleteOnTaskEnd
		cfg := definition.parameters
		if result.ModelCalls >= cfg.MaxModelCalls {
			return result, ErrModelCallLimit
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		preparation, err := a.prepareContext(ctx, task, result.ModelCalls+1, definition)
		if err != nil {
			return result, err
		}
		if notice := a.backgroundNotice(); notice != "" {
			preparation.SystemNotices = append(preparation.SystemNotices, notice)
		}
		a.mu.Lock()
		updateNoticeCount := len(a.updateNotices)
		preparation.SystemNotices = append(preparation.SystemNotices, a.updateNotices...)
		a.mu.Unlock()
		history := a.requestHistory()
		systemPrompt, tools, err := a.composeSystemPrompt(ctx, task, result.ModelCalls+1, history, definition, continuationText)
		if err != nil {
			return result, err
		}
		continuationText = nil
		notices := make([]model.Message, 0, len(preparation.SystemNotices))
		for _, notice := range preparation.SystemNotices {
			notices = append(notices, model.NewMessage(model.MessageInput{Role: model.User, Text: "[System notice]\n" + notice}))
		}
		// Message order is frozen, payloads are immutable, and schemas are normalized.
		imageRequest, err := model.PrepareImageInput(cfg.Model, model.NewRequest(model.RequestInput{SystemPrompt: systemPrompt, Messages: history, Tools: tools, RequestOnlyMessages: notices}), cfg.Images)
		if err != nil {
			return result, err
		}
		prepared := &PreparedRequest{model: cfg.Model, request: imageRequest}
		prepared, err = a.manageContext(ctx, task, result.ModelCalls+1, definition, prepared, &result.Usage)
		if err != nil {
			return result, err
		}
		projected, err := model.PrepareImageInput(cfg.Model, prepared.request, cfg.Images)
		if err != nil {
			return result, err
		}
		if !sameImageMessages(prepared.request, projected) {
			prepared = &PreparedRequest{model: cfg.Model, request: projected}
		}
		requestCtx, cancel := context.WithTimeout(ctx, cfg.ModelTimeout)
		callStarted := time.Now()
		response, err, invoked := a.generate(requestCtx, definition, task.id, result.ModelCalls+1, prepared, func() {
			result.ModelCalls++
			emit(diagnosticEvent{Kind: tracing.EventModelStart, ModelCall: result.ModelCalls})
			a.consumeUpdateNotices(updateNoticeCount)
		})
		prepared.recordTokenCount(response.InputTokenCount)
		cancel()
		if !invoked {
			return result, err
		}
		if a.session.tracing != nil {
			turnPending = true
			turnStarted = callStarted
			turnEvent = diagnosticEvent{Kind: tracing.EventTurnEnd, ModelCall: result.ModelCalls, Usage: response.Usage}
		}
		result.Usage.Add(response.Usage)
		result.StopReason = response.StopReason
		emit(diagnosticEvent{Kind: tracing.EventModelEnd, InputTokenCount: prepared.CachedTokenCount(), ModelCall: result.ModelCalls,
			Duration: time.Since(callStarted), Usage: response.Usage, Err: err})
		if logErr := a.logTokenCount(result.ModelCalls, prepared.CachedTokenCount()); logErr != nil {
			return result, logErr
		}
		if err != nil {
			var identityErr *identityAllocationError
			if errors.Is(err, ErrInvalidResponse) || errors.As(err, &identityErr) {
				return result, err
			}
			if response.Message.Role() == model.Assistant && !response.Message.Replay().Empty() {
				if appendErr := a.appendMessage(response.Message); appendErr != nil {
					return result, appendErr
				}
			}
			return result, &ProviderError{err}
		}
		if appendErr := a.appendMessage(response.Message); appendErr != nil {
			return result, appendErr
		}
		a.mu.Lock()
		a.observation = &ModelObservation{Model: cfg.Model, Request: prepared, OutputTokens: response.Usage.OutputTokens}
		a.mu.Unlock()
		switch response.StopReason {
		case model.OutputLimit:
			return result, ErrOutputLimit
		case model.Refusal:
			return result, ErrRefusal
		case model.Blocked:
			return result, ErrBlocked
		case model.Complete:
			if definition.outputSchema != nil {
				endTurn(nil)
				work, err := a.taskBoundary(ctx, task, true, CompletionDelivery)
				if err != nil {
					return result, err
				}
				if !work {
					continuationText = new("Return the final result by calling submit_result alone with an object matching its schema.")
				}
				continue
			}
			candidate := result
			candidate.Text = response.Message.Text()
			endTurn(nil)
			done, feedback, err := a.tryEndTask(ctx, task, definition, candidate)
			if err != nil {
				return result, err
			}
			if done {
				result.Text = candidate.Text
				return result, nil
			}
			continuationText = feedback
		case model.ToolCalls:
			calls := response.Message.ToolCalls()
			if definition.outputSchema != nil && hasSubmission(calls) {
				candidate, err := a.submitResult(ctx, calls, definition, task.id, &result, emit)
				if err != nil {
					return result, err
				}
				endTurn(nil)
				if candidate != nil {
					done, feedback, err := a.tryEndTask(ctx, task, definition, *candidate)
					if err != nil {
						return result, err
					}
					if done {
						return *candidate, nil
					}
					continuationText = feedback
				}
				toolBoundary = true
				continue
			}
			// No tool side effects when there is no budget to consume their results.
			if result.ModelCalls == cfg.MaxModelCalls {
				return result, ErrModelCallLimit
			}
			executor := toolExecutor{agent: a, definition: definition, registry: definition.tools, limit: cfg.MaxConcurrentTools, timeout: cfg.ToolTimeout, taskID: task.id, emit: emit}
			results, count := executor.execute(ctx, calls)
			result.ToolCalls += count
			if err := a.appendMessage(model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: results})); err != nil {
				return result, err
			}
			if err := ctx.Err(); err != nil {
				return result, err
			}
			toolBoundary = true
		default:
			return result, fmt.Errorf("%w: unknown stop reason %q", ErrInvalidResponse, response.StopReason)
		}
		endTurn(nil)
	}
}

func validateCalls(calls model.List[model.ToolCall]) error {
	if calls.Len() == 0 {
		return fmt.Errorf("%w: empty tool batch", ErrInvalidResponse)
	}
	seen := make(map[string]bool, calls.Len())
	for _, c := range calls.All() {
		if c.ID() == "" || c.Name() == "" || seen[c.ID()] {
			return fmt.Errorf("%w: missing or duplicate tool-call ID/name", ErrInvalidResponse)
		}
		seen[c.ID()] = true
	}
	return nil
}

// Clients returns the session agent's immutable provider client registry.
func (a *Session) Clients() *model.ClientSet { return a.configuration().clients }
