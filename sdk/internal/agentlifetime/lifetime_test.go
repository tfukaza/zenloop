package agentlifetime

import (
	"context"
	"errors"
	"testing"
)

func TestParentCancellationAndCleanupCompletionAreDistinct(t *testing.T) {
	parent := New(t.Context())
	child := New(parent.Context)
	parent.Cancel()

	<-child.Context.Done()
	if err := child.Context.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("child cancellation: %v", err)
	}
	select {
	case <-child.Done():
		t.Fatal("child reported cleanup complete after cancellation alone")
	default:
	}
	child.Finish()
	<-child.Done()
	select {
	case <-parent.Done():
		t.Fatal("finishing the child signaled parent completion")
	default:
	}
	parent.Finish()
	<-parent.Done()
}
