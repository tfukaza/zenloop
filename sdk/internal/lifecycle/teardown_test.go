package lifecycle

import (
	"context"
	"testing"
)

func TestDeletionOwnsCleanupWhenItStartsFirst(t *testing.T) {
	teardown := NewTeardown()
	if teardown.Ending() {
		t.Fatal("new agent is ending")
	}
	started, closing := teardown.BeginDelete()
	if !started || closing || teardown.BeginClose() {
		t.Fatal("deletion did not claim cleanup")
	}
	assertCompletion(t, teardown.Closed(), false)
	assertCompletion(t, teardown.Deleted(), false)
	teardown.FinishDelete(closing)
	assertCompletion(t, teardown.Closed(), true)
	assertCompletion(t, teardown.Deleted(), true)
	if teardown.Ending() {
		t.Fatal("completed deletion is still ending")
	}
}

func TestDeletionJoinsExistingClose(t *testing.T) {
	teardown := NewTeardown()
	if !teardown.BeginClose() || teardown.BeginClose() || !teardown.Ending() {
		t.Fatal("close did not claim cleanup exactly once")
	}
	started, closing := teardown.BeginDelete()
	if !started || !closing {
		t.Fatal("deletion did not join the existing close")
	}
	if startedAgain, _ := teardown.BeginDelete(); startedAgain {
		t.Fatal("deletion started twice")
	}
	teardown.FinishClose()
	assertCompletion(t, teardown.Closed(), true)
	assertCompletion(t, teardown.Deleted(), false)
	if !teardown.Ending() {
		t.Fatal("ending returned false before deletion completed")
	}
	teardown.FinishDelete(closing)
	assertCompletion(t, teardown.Deleted(), true)
}

func TestWaitPrefersCompletedCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan struct{})
	if err := Wait(ctx, done); err != context.Canceled {
		t.Fatalf("pending cleanup wait returned %v", err)
	}
	close(done)
	if err := Wait(ctx, done); err != nil {
		t.Fatalf("completed cleanup wait returned %v", err)
	}
}

func assertCompletion(t *testing.T, done <-chan struct{}, expected bool) {
	t.Helper()
	signaled := false
	select {
	case <-done:
		signaled = true
	default:
	}
	if signaled != expected {
		t.Fatalf("completion signaled = %v, want %v", signaled, expected)
	}
}
