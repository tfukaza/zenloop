---
layout: ../../../../layouts/Docs.astro
title: "sdk/tracing API"
---

# sdk/tracing API


Import `github.com/tfukaza/zenloop/sdk/tracing`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/tracing)

```go
package tracing // import "github.com/tfukaza/zenloop/sdk/tracing"

Package tracing defines Zenloop-native execution records independent of
exporters.

CONSTANTS

const (
	// KindSession identifies session spans.
	KindSession = "session"
	// KindTask identifies task spans.
	KindTask = "task"
	// KindModel identifies model spans.
	KindModel = "model"
	// KindTool identifies tool spans.
	KindTool = "tool"
	// KindToolExecution identifies tool execution spans.
	KindToolExecution = "tool_execution"
	// KindCompaction identifies compaction spans.
	KindCompaction = "compaction"
	// KindWorkerRPC identifies worker rpc spans.
	KindWorkerRPC = "worker_rpc"
	// KindWorkerExecution identifies worker execution spans.
	KindWorkerExecution = "worker_execution"
)
    Native span kinds identify execution lifetimes.

const (
	// EventTaskStart identifies task start diagnostics.
	EventTaskStart = "task_start"
	// EventTaskEnd identifies task end diagnostics.
	EventTaskEnd = "task_end"
	// EventTurnEnd identifies turn end diagnostics.
	EventTurnEnd = "turn_end"
	// EventModelStart identifies model start diagnostics.
	EventModelStart = "model_start"
	// EventModelEnd identifies model end diagnostics.
	EventModelEnd = "model_end"
	// EventToolStart identifies tool start diagnostics.
	EventToolStart = "tool_start"
	// EventToolEnd identifies tool end diagnostics.
	EventToolEnd = "tool_end"
	// EventSchedulingFailed identifies scheduling failed diagnostics.
	EventSchedulingFailed = "scheduling_failed"
	// EventDeliveryCommitted identifies delivery committed diagnostics.
	EventDeliveryCommitted = "delivery_committed"
	// EventDeliveryDeferred identifies delivery deferred diagnostics.
	EventDeliveryDeferred = "delivery_deferred"
	// EventWakeSuppressed identifies wake suppressed diagnostics.
	EventWakeSuppressed = "wake_suppressed"
	// EventWorkStart identifies work start diagnostics.
	EventWorkStart = "work_start"
	// EventWorkEnd identifies work end diagnostics.
	EventWorkEnd = "work_end"
	// EventToolRejected identifies a tool rejected before execution admission.
	EventToolRejected = "tool.rejected"

	// EventToolQueued identifies tool.queued diagnostics.
	EventToolQueued = "tool.queued"
	// EventTaskChildWait identifies task.child wait diagnostics.
	EventTaskChildWait = "task.child_wait"
	// EventModelRejected identifies model.rejected diagnostics.
	EventModelRejected = "model.rejected"
	// EventSessionCompleted identifies the adapter completion log for session.
	EventSessionCompleted = KindSession + ".completed"
	// EventTaskCompleted identifies the adapter completion log for task.
	EventTaskCompleted = KindTask + ".completed"
	// EventModelCompleted identifies the adapter completion log for model.
	EventModelCompleted = KindModel + ".completed"
	// EventToolCompleted identifies the adapter completion log for tool.
	EventToolCompleted = KindTool + ".completed"
	// EventToolExecutionCompleted identifies the adapter completion log for tool execution.
	EventToolExecutionCompleted = KindToolExecution + ".completed"
	// EventCompactionCompleted identifies the adapter completion log for compaction.
	EventCompactionCompleted = KindCompaction + ".completed"
	// EventWorkerRPCCompleted identifies the adapter completion log for worker rpc.
	EventWorkerRPCCompleted = KindWorkerRPC + ".completed"
	// EventWorkerExecutionCompleted identifies the adapter completion log for worker execution.
	EventWorkerExecutionCompleted = KindWorkerExecution + ".completed"
	// EventMessagingRegistered identifies the broker registered diagnostic.
	EventMessagingRegistered = "messaging.registered"
	// EventMessagingUnregistered identifies the broker unregistered diagnostic.
	EventMessagingUnregistered = "messaging.unregistered"
	// EventMessagingPublished identifies the broker published diagnostic.
	EventMessagingPublished = "messaging.published"
	// EventMessagingInspected identifies the broker inspected diagnostic.
	EventMessagingInspected = "messaging.inspected"
	// EventMessagingConsumed identifies the broker consumed diagnostic.
	EventMessagingConsumed = "messaging.consumed"
	// EventMessagingConsumeFailed identifies the broker consume failed diagnostic.
	EventMessagingConsumeFailed = "messaging.consume_failed"
	// EventMessagingRejected identifies the broker rejected diagnostic.
	EventMessagingRejected = "messaging.rejected"
	// EventMessagingClosed identifies the broker closed diagnostic.
	EventMessagingClosed = "messaging.closed"
	// EventMessagingQueueCreated identifies the broker queue created diagnostic.
	EventMessagingQueueCreated = "messaging.queue_created"
	// EventMessagingSubscribed identifies the broker subscribed diagnostic.
	EventMessagingSubscribed = "messaging.subscribed"
	// EventMessagingUnsubscribed identifies the broker unsubscribed diagnostic.
	EventMessagingUnsubscribed = "messaging.unsubscribed"
	// EventMessagingQueueClosing identifies the broker queue closing diagnostic.
	EventMessagingQueueClosing = "messaging.queue_closing"
	// EventMessagingQueueReopened identifies the broker queue reopened diagnostic.
	EventMessagingQueueReopened = "messaging.queue_reopened"
	// EventMessagingQueueDeleted identifies the broker queue deleted diagnostic.
	EventMessagingQueueDeleted = "messaging.queue_deleted"
)
    Native event kinds identify instantaneous diagnostics.


FUNCTIONS

func ExtractTraceparent(ctx context.Context, value string) context.Context
    ExtractTraceparent accepts version 00 identities only and preserves
    cancellation.

func Traceparent(ctx context.Context) string
    Traceparent returns the current identity in W3C version 00 format.

func WithContext(ctx context.Context, c SpanContext) context.Context
    WithContext attaches identity while retaining the original lifetime and
    values.


TYPES

type Config struct {
	Content    ContentConfig
	Processors []Processor
	Logger     *slog.Logger
}
    Config transfers processor lifecycle ownership to a provider.

type Content struct{ Kind, Text string }
    Content is application-approved readable data, never native provider replay.

type ContentConfig struct {
	ModelInput, ModelOutput, ToolArguments, ToolResults, Errors bool
	MaxBytesPerField, MaxBytesPerRecord                         int
	Filter                                                      func(context.Context, Content) (string, bool)
}
    ContentConfig explicitly enables payload categories. Filter runs before
    truncation. Record limits count content values across operation and result
    attributes, excluding metadata.

type ContextBridge interface {
	Parent(context.Context) SpanContext
	Bind(context.Context, SpanSnapshot) context.Context
}
    ContextBridge connects native operations to an external instrumentation
    context. Bind must preserve the parent's values, cancellation, and deadline.

type Event struct {
	Kind         string             `json:"kind"`
	Time         time.Time          `json:"time"`
	Context      SpanContext        `json:"context"`
	Attributes   map[string]string  `json:"attributes,omitempty"`
	Measurements map[string]float64 `json:"measurements,omitempty"`
}
    Event describes instantaneous diagnostic activity without runtime handles.

type Operation struct {
	Name       string            `json:"name"`
	Kind       string            `json:"kind"`
	Attributes map[string]string `json:"attributes,omitempty"`
}
    Operation describes the operation being started. Attributes contain metadata
    only.

type Processor interface {
	OnTraceStart(context.Context, TraceSnapshot)
	OnTraceEnd(context.Context, TraceSnapshot)
	OnSpanStart(context.Context, SpanSnapshot)
	OnSpanEnd(context.Context, SpanSnapshot)
	OnEvent(context.Context, Event)
	ForceFlush(context.Context) error
	Shutdown(context.Context) error
}
    Processor observes synchronous lifecycle notifications outside runtime
    locks. Implementations must support concurrency, return promptly, and honor
    flush deadlines.

type ProcessorBase struct{}
    ProcessorBase supplies no-op methods for processors interested in selected
    records.

func (ProcessorBase) ForceFlush(context.Context) error

func (ProcessorBase) OnEvent(context.Context, Event)

func (ProcessorBase) OnSpanEnd(context.Context, SpanSnapshot)

func (ProcessorBase) OnSpanStart(context.Context, SpanSnapshot)

func (ProcessorBase) OnTraceEnd(context.Context, TraceSnapshot)

func (ProcessorBase) OnTraceStart(context.Context, TraceSnapshot)

func (ProcessorBase) Shutdown(context.Context) error

type Provider struct {
	// Has unexported fields.
}
    Provider owns processors. Sessions borrow it; close sessions and finish
    ForceFlush calls before Shutdown. Concurrent Shutdown calls are safe.
    After shutdown begins, lifecycle calls are disabled and ForceFlush waits for
    shutdown and returns its result without invoking processors again.

func FromContext(ctx context.Context) *Provider
    FromContext returns the provider of the enclosing operation, or nil.

func NewProvider(c Config) (*Provider, error)
    NewProvider snapshots configuration and permits at most one context bridge.

func (p *Provider) Capture(ctx context.Context, kind, text string) (result string, keep bool)
    Capture filters enabled content and bounds the resulting UTF-8 field.

func (p *Provider) Captures(kind string) bool
    Captures reports whether an expensive payload should be prepared at all.

func (p *Provider) Emit(ctx context.Context, e Event)
    Emit publishes a diagnostic event. Payload maps are independently copied for
    each processor.

func (p *Provider) ForceFlush(ctx context.Context) error
    ForceFlush drains completed records without ending active operations.

func (p *Provider) Shutdown(ctx context.Context) error
    Shutdown shuts owned processors down once. ctx bounds waiting as well as
    processor cleanup.

func (p *Provider) StartSpan(ctx context.Context, o Operation) (context.Context, *Span)
    StartSpan starts an operation and binds optional external instrumentation.

func (p *Provider) StartTrace(ctx context.Context, name string) (context.Context, *Trace)
    StartTrace starts a native trace, joining an existing parent trace when
    present.

type Result struct {
	Outcome      string             `json:"outcome"`
	Attributes   map[string]string  `json:"result_attributes,omitempty"`
	Measurements map[string]float64 `json:"measurements,omitempty"`
}
    Result contains the terminal classification and nonadditive measurements.

type Span struct {
	// Has unexported fields.
}
    Span is an operation handle. End publishes exactly one completion.

func (s *Span) End(r Result)
    End records the runtime's terminal measurements; repeated calls do nothing.

type SpanContext struct {
	TraceID string `json:"trace_id"`
	SpanID  string `json:"span_id"`
	Flags   byte   `json:"flags"`
}
    SpanContext identifies an operation independently of its cancellation
    lifetime.

func Context(ctx context.Context) SpanContext
    Context returns the native operation identity carried by ctx.

type SpanSnapshot struct {
	Operation `json:"operation"`
	Context   SpanContext   `json:"context"`
	Parent    SpanContext   `json:"parent"`
	StartedAt time.Time     `json:"started_at"`
	EndedAt   time.Time     `json:"ended_at,omitempty"`
	Duration  time.Duration `json:"duration_ns"`
	Result    `json:"result"`
}
    SpanSnapshot is an independently owned observation of one operation.

type Trace struct {
	// Has unexported fields.
}
    Trace is a session trace handle. End is safe to call repeatedly.

func (t *Trace) End()
    End publishes trace completion without shutting down its provider.

type TraceSnapshot struct {
	ID        string    `json:"trace_id"`
	Name      string    `json:"name"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitempty"`
}
    TraceSnapshot describes a session trace.
```
