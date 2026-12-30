package tracing_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tracing"
)

func TestCompletedEventMatchesEveryNativeSpanKind(t *testing.T) {
	for _, tc := range []struct{ kind, constant, want string }{
		{tracing.KindSession, tracing.EventSessionCompleted, "session.completed"},
		{tracing.KindTask, tracing.EventTaskCompleted, "task.completed"},
		{tracing.KindModel, tracing.EventModelCompleted, "model.completed"},
		{tracing.KindTool, tracing.EventToolCompleted, "tool.completed"},
		{tracing.KindToolExecution, tracing.EventToolExecutionCompleted, "tool_execution.completed"},
		{tracing.KindCompaction, tracing.EventCompactionCompleted, "compaction.completed"},
		{tracing.KindWorkerRPC, tracing.EventWorkerRPCCompleted, "worker_rpc.completed"},
		{tracing.KindWorkerExecution, tracing.EventWorkerExecutionCompleted, "worker_execution.completed"},
	} {
		if got := tracing.CompletedEvent(tc.kind); got != tc.want || tc.constant != tc.want {
			t.Errorf("CompletedEvent(%q)=%q constant=%q want %q", tc.kind, got, tc.constant, tc.want)
		}
	}
	if got := tracing.CompletedEvent("application"); got != "application.completed" {
		t.Errorf("application span completion=%q", got)
	}
}

func TestIsStartEventSelectsOnlyNativeStarts(t *testing.T) {
	for kind, want := range map[string]bool{
		tracing.EventTaskStart:  true,
		tracing.EventModelStart: true,
		tracing.EventToolStart:  true,
		tracing.EventWorkStart:  true,
		tracing.EventTaskEnd:    false,
		tracing.EventModelEnd:   false,
		tracing.EventToolEnd:    false,
		tracing.EventWorkEnd:    false,
		tracing.EventToolQueued: false,
		"application_start":     false,
		"":                      false,
	} {
		if got := tracing.IsStartEvent(kind); got != want {
			t.Errorf("IsStartEvent(%q)=%v want %v", kind, got, want)
		}
	}
}

func TestOutcomeClassifiesErrors(t *testing.T) {
	failure := errors.New("failed")
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, "success"},
		{"deadline", context.DeadlineExceeded, "timeout"},
		{"wrapped deadline", fmt.Errorf("generate: %w", context.DeadlineExceeded), "timeout"},
		{"canceled", context.Canceled, "canceled"},
		{"wrapped canceled", fmt.Errorf("generate: %w", context.Canceled), "canceled"},
		{"deadline with cancellation", errors.Join(context.Canceled, context.DeadlineExceeded), "timeout"},
		{"canceled with failure", errors.Join(failure, context.Canceled), "canceled"},
		{"failure", failure, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tracing.Outcome(tc.err); got != tc.want {
				t.Errorf("Outcome(%v)=%q want %q", tc.err, got, tc.want)
			}
		})
	}
}
