package tracing

import (
	"context"
	"errors"
)

// Native span kinds identify execution lifetimes.
const (
	KindSession = "session"
	KindTask    = "task"
	KindModel   = "model"
	// KindTool spans the admitted tool call, including coordination and result handling.
	KindTool = "tool"
	// KindToolExecution spans the invocation of the tool implementation.
	KindToolExecution = "tool_execution"
	KindCompaction    = "compaction"
	// KindWorkerRPC covers an outbound request to the tool worker.
	KindWorkerRPC = "worker_rpc"
	// KindWorkerExecution covers the worker-side invocation.
	KindWorkerExecution = "worker_execution"
)

// Native event kinds identify instantaneous diagnostics.
const (
	EventTaskStart         = "task_start"
	EventTaskEnd           = "task_end"
	EventTurnEnd           = "turn_end"
	EventModelStart        = "model_start"
	EventModelEnd          = "model_end"
	EventToolStart         = "tool_start"
	EventToolEnd           = "tool_end"
	EventSchedulingFailed  = "scheduling_failed"
	EventDeliveryCommitted = "delivery_committed"
	EventDeliveryDeferred  = "delivery_deferred"
	EventWakeSuppressed    = "wake_suppressed"
	EventWorkStart         = "work_start"
	EventWorkEnd           = "work_end"
	// EventToolRejected records a tool rejected before execution admission.
	EventToolRejected = "tool.rejected"

	// EventToolQueued reports elapsed queue time when the invocation can begin.
	EventToolQueued = "tool.queued"
	// EventTaskChildWait reports time spent waiting for participating children.
	EventTaskChildWait = "task.child_wait"
	// EventModelRejected records a model request rejected before generation.
	EventModelRejected = "model.rejected"

	// Exporters use the completion records to describe finished spans.
	// CompletedEvent derives the same name from any span kind.
	EventSessionCompleted         = KindSession + completedSuffix
	EventTaskCompleted            = KindTask + completedSuffix
	EventModelCompleted           = KindModel + completedSuffix
	EventToolCompleted            = KindTool + completedSuffix
	EventToolExecutionCompleted   = KindToolExecution + completedSuffix
	EventCompactionCompleted      = KindCompaction + completedSuffix
	EventWorkerRPCCompleted       = KindWorkerRPC + completedSuffix
	EventWorkerExecutionCompleted = KindWorkerExecution + completedSuffix

	EventMessagingRegistered      = "messaging.registered"
	EventMessagingUnregistered    = "messaging.unregistered"
	EventMessagingPublished       = "messaging.published"
	EventMessagingInspected       = "messaging.inspected"
	EventMessagingConsumed        = "messaging.consumed"
	EventMessagingConsumeFailed   = "messaging.consume_failed"
	EventMessagingRejected        = "messaging.rejected"
	EventMessagingClosed          = "messaging.closed"
	EventMessagingChannelCreated  = "messaging.channel_created"
	EventMessagingSubscribed      = "messaging.subscribed"
	EventMessagingUnsubscribed    = "messaging.unsubscribed"
	EventMessagingChannelClosing  = "messaging.channel_closing"
	EventMessagingChannelReopened = "messaging.channel_reopened"
	EventMessagingChannelDeleted  = "messaging.channel_deleted"
)

const completedSuffix = ".completed"

// CompletedEvent returns the event kind that describes a finished span of
// spanKind. Span kinds are open; application-defined kinds are named the same way.
func CompletedEvent(spanKind string) string { return spanKind + completedSuffix }

// IsStartEvent reports whether kind is a native event announcing work that a
// later end event completes. Application-defined kinds are never start events.
func IsStartEvent(kind string) bool {
	switch kind {
	case EventTaskStart, EventModelStart, EventToolStart, EventWorkStart:
		return true
	}
	return false
}

// Outcomes classify how an operation ended, in Result.Outcome and in the
// "outcome" attribute of events.
const (
	OutcomeSuccess  = "success"
	OutcomeTimeout  = "timeout"
	OutcomeCanceled = "canceled"
	OutcomeError    = "error"
)

// Outcome classifies err: nil is OutcomeSuccess, an expired deadline is
// OutcomeTimeout even when err also carries a cancellation, a cancellation is
// OutcomeCanceled, and any other error is OutcomeError.
func Outcome(err error) string {
	switch {
	case err == nil:
		return OutcomeSuccess
	case errors.Is(err, context.DeadlineExceeded):
		return OutcomeTimeout
	case errors.Is(err, context.Canceled):
		return OutcomeCanceled
	}
	return OutcomeError
}
