package sdk

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/wordid"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/work"
)

type countingRejectedIDs struct{ calls int }

func (a *countingRejectedIDs) Next(context.Context, string) (string, error) {
	a.calls++
	return "", errors.New("allocator unavailable")
}

func TestCapacityBlockedScheduling(t *testing.T) {
	for _, completed := range []bool{false, true} {
		t.Run(fmt.Sprint(completed), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var calls atomic.Int32
			m := transcriptResponse(func(ctx context.Context, r model.Request) (model.Response, error) {
				calls.Add(1)
				return transcriptModel{}.Generate(ctx, r)
			})
			s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: m}}, SessionConfig{WorkingDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			ids := &countingRejectedIDs{}
			s.session.mu.Lock()
			s.session.ids = ids
			s.session.runningSubagents = s.session.workLimits.MaxSubagentTasks
			s.session.mu.Unlock()
			h := &OperationHandle{done: make(chan struct{})}
			instruction := "queued"
			a := &Session{started: true, id: "child", session: s.session, ctx: s.ctx, parentID: "unregistered-parent", preparedDefinition: s.preparedDefinition, pending: []pendingOperation{{operation: Operation{Message: &instruction, Urgency: messaging.Urgent}, handle: h, bytes: len(instruction)}}, pendingBytes: len(instruction)}
			if completed {
				a.completions = []completion{{id: "tool", kind: work.ToolKind, status: work.Completed, text: "done"}}
			}
			s.session.scheduleAgent(a)
			a.workers.Wait()
			if ids.calls != 0 || a.failed || len(a.pending) != 1 {
				t.Fatalf("blocked agent allocated or failed: calls=%d failed=%v pending=%d", ids.calls, a.failed, len(a.pending))
			}
			if completed && (len(a.completions) != 0 || !a.continuation || len(a.history.nodes) != 1) {
				t.Fatal("completion not retained in history for later continuation")
			}
			s.session.mu.Lock()
			s.session.runningSubagents = 0
			s.session.ids = wordid.Local()
			s.session.mu.Unlock()
			s.session.scheduleAgent(a)
			task, err := h.Wait(ctx)
			if err != nil || task == nil {
				t.Fatalf("resumed operation: task=%v err=%v", task, err)
			}
			if _, err = task.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			a.workers.Wait()
			if calls.Load() != 1 || len(a.tasks) != 1 {
				t.Fatalf("resumed calls=%d tasks=%d", calls.Load(), len(a.tasks))
			}

		})
	}
}

func TestTakeOperationsOrdering(t *testing.T) {
	a := &Session{session: &sessionRuntime{limits: QueueLimits{BatchSize: 2}}}
	for i, u := range []messaging.Urgency{messaging.Normal, messaging.Urgent, messaging.Normal, messaging.Urgent, messaging.Urgent} {
		msg := fmt.Sprint(i)
		a.pending = append(a.pending, pendingOperation{operation: Operation{Message: &msg, Urgency: u}, handle: &OperationHandle{}, bytes: 1})
		a.pendingBytes++
	}
	for _, tc := range []struct {
		all  bool
		want []string
	}{{false, []string{"1", "3"}}, {true, []string{"4", "0"}}, {true, []string{"2"}}} {
		batch := a.takeOperations(tc.all)
		if len(batch) != len(tc.want) {
			t.Fatalf("batch size=%d want %d", len(batch), len(tc.want))
		}
		for i, p := range batch {
			if *p.operation.Message != tc.want[i] {
				t.Fatalf("batch[%d]=%s want %s", i, *p.operation.Message, tc.want[i])
			}
		}
		if a.pendingBytes != len(a.pending) {
			t.Fatalf("byte accounting=%d pending=%d", a.pendingBytes, len(a.pending))
		}
	}
}

func BenchmarkUrgentBoundaryNormalQueue(b *testing.B) {
	for _, n := range []int{0, 100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			a := &Session{session: &sessionRuntime{limits: QueueLimits{BatchSize: 32}}}
			for range n {
				a.pending = append(a.pending, pendingOperation{operation: Operation{Urgency: messaging.Normal}, handle: &OperationHandle{}})
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				a.takeOperations(false)
			}
		})
	}
}
func BenchmarkWaitIdleHistory(b *testing.B) {
	for _, n := range []int{30, 3000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s := &sessionRuntime{ctx: b.Context(), changed: make(chan struct{})}
			a := &Session{session: s}
			s.agents = []*Session{a}
			for range n {
				a.history.appendMessage(model.NewMessage(model.MessageInput{Role: model.User, Text: "hello"}))
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := s.WaitIdle(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
