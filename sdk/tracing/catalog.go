package tracing

// Native span kinds identify execution lifetimes.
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

// Native event kinds identify instantaneous diagnostics.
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
