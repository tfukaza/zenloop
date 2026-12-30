package identity

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/wordid"
)

func TestAllocatorAuthorities(t *testing.T) {
	assertReadable := func(t *testing.T, allocator wordid.Allocator, prefix string) {
		t.Helper()
		id, err := allocator.Next(t.Context(), prefix)
		if err != nil {
			t.Fatal(err)
		}
		suffix, ok := strings.CutPrefix(id, prefix+"-")
		if !ok || !wordid.Valid(suffix) {
			t.Fatalf("expected a readable %q identity, got %q", prefix, id)
		}
	}

	local := New(nil, false)
	assertReadable(t, local.Session, "task")
	assertReadable(t, local.Tool, "tool")

	var broker wordid.Generator
	reservations := 0
	reserve := func(_ context.Context, count int) ([]string, error) {
		reservations++
		return broker.Reserve(count)
	}
	remote := New(reserve, false)
	assertReadable(t, remote.Session, "task")
	assertReadable(t, remote.Tool, "tool")
	if reservations != 1 {
		t.Fatalf("session and tool did not share the broker reservation, got %d reservations", reservations)
	}

	durable := New(reserve, true)
	id, err := durable.Session.Next(t.Context(), "Saved Task")
	suffix, ok := strings.CutPrefix(id, "saved-task-")
	if err != nil || !ok || suffix == "" || wordid.Valid(suffix) || reservations != 1 {
		t.Fatalf("durable session ID %q, reservations %d, error %v", id, reservations, err)
	}
	assertReadable(t, durable.Tool, "tool")
	if reservations != 2 {
		t.Fatalf("durable session's tool did not use the broker, got %d reservations", reservations)
	}
}

func TestBrokerFailureDoesNotSwitchAuthorities(t *testing.T) {
	unavailable := errors.New("broker unavailable")
	remote := New(func(context.Context, int) ([]string, error) {
		return nil, unavailable
	}, false)
	if id, err := remote.Session.Next(t.Context(), "task"); id != "" || !errors.Is(err, unavailable) {
		t.Fatalf("ID %q, error %v", id, err)
	}
}

func TestCanceledDurableAllocation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if id, err := New(nil, true).Session.Next(ctx, "task"); id != "" || err != context.Canceled {
		t.Fatalf("ID %q, error %v", id, err)
	}
}
