package scheduler

import (
	"context"
	"testing"
	"time"
)

func TestLoopCoalescesWakeupsAndNotifiesCurrentWaiters(t *testing.T) {
	var loop Loop
	first := loop.Changed()
	loop.Notify()
	select {
	case <-first:
	default:
		t.Fatal("idle notification did not wake a waiter")
	}
	second := loop.Changed()
	select {
	case <-second:
		t.Fatal("new waiter inherited the previous notification")
	default:
	}

	loop.Signal()
	loop.Signal()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	scans := 0
	loop.Run(ctx, 0, func() {
		scans++
		select {
		case <-loop.wakeups():
			t.Error("wakeups were queued separately")
		default:
		}
		cancel()
	}, nil)
	if scans != 1 {
		t.Fatalf("scheduler ran %d scans, want one", scans)
	}
}
