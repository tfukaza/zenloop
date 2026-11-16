package sdk

import (
	"testing"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

func TestClaimRemovesQueuedMessageBeforeApplication(t *testing.T) {
	text := "pending"
	handle := &OperationHandle{id: "operation", done: make(chan struct{})}
	s := &sessionRuntime{limits: QueueLimits{BatchSize: 1}}
	a := &Session{session: s, pendingBytes: len(text), pending: []pendingOperation{{operation: Operation{Message: &text, Urgency: messaging.Normal}, handle: handle, bytes: len(text)}}}
	if len(a.QueuedMessages()) != 1 {
		t.Fatal("pending message absent")
	}
	claimed := a.takeOperations(true)
	if len(claimed) != 1 || len(a.QueuedMessages()) != 0 {
		t.Fatal("claim did not remove queued snapshot")
	}
	select {
	case <-handle.Done():
		t.Fatal("claim incorrectly resolved application handle")
	default:
	}
}
