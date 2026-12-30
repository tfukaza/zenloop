package sdk

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/internal/identity"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/work"
)

type noInference struct{ t *testing.T }

func (noInference) ModelID() string { return "test" }

func (m noInference) Generate(context.Context, model.Request) (model.Response, error) {
	m.t.Error("unexpected inference after transcript failure")
	return model.Response{}, nil
}

func TestOperationBatchFlushFailurePreservesAcceptedHandles(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	terminal := make(chan TaskResultContext, 1)
	s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}, Callbacks: AgentCallbacks{AfterTask: []AfterTaskCallback{func(c TaskResultContext) { terminal <- c }}}}, SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	var handles []*OperationHandle
	err = s.EditContext(ctx, func(ContextEditContext) error {
		if err := s.transcript.file.Close(); err != nil {
			return err
		}
		for _, text := range []string{"first", "second"} {
			h, err := s.Submit(ctx, Operation{Input: &UserMessage{Text: text}, Urgency: messaging.Normal})
			if err != nil {
				return err
			}
			handles = append(handles, h)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range handles {
		if _, err = h.Wait(ctx); err != nil {
			t.Fatalf("accepted operation failed: %v", err)
		}
	}
	select {
	case outcome := <-terminal:
		if outcome.Status != work.Failed || outcome.Err == nil || outcome.Result.ModelCalls != 1 || outcome.Result.Text != "" {
			t.Fatalf("flush failure outcome: %+v", outcome)
		}
	case <-ctx.Done():
		t.Fatal("task did not resolve after flush failure")
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartInputTask(UserMessage{Text: "reject"}); err != ErrAgentFailed {
		t.Fatalf("failed agent admitted work: %v", err)
	}
}

func TestBrokerTranscriptFailureRetainsDeliveryAndCloseIsIdempotent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	b, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{MaxAgents: 4, MaxChannels: 32, MaxPendingMessages: 4, MaxPendingBytes: 1000, MaxInboxMessages: 4, MaxInboxBytes: 1000, MaxMessageBytes: 100}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close(context.Background()) })
	sender, err := b.Register(ctx, "sender")
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: noInference{t}}}, SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: t.TempDir(), Messaging: b, Delivery: DeliveryConfig{DisableIdleWakeup: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })

	if err := s.transcript.file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := sender.Send(ctx, s.ID(), messaging.Outgoing{Body: "retain"}); err != nil {
		t.Fatal(err)
	}
	_, err = s.DeliverPending(ctx)
	if err == nil {
		t.Fatal("expected transcript failure")
	}
	messages, err := s.inbox.Peek(ctx, messaging.ReadOptions{MaxMessages: 4, MaxBytes: 1000})
	if err != nil || len(messages) != 1 {
		t.Fatalf("delivery lost: %v %v", messages, err)
	}
	if err = b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	// The deliberately closed log reports its own close error, but files still close.
	_ = s.Close(ctx)
	_ = s.Close(ctx)
}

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
			m := modelFunc(func(ctx context.Context, r model.Request) (model.Response, error) {
				calls.Add(1)
				return transcriptModel{}.Generate(ctx, r)
			})
			s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: m}}, SessionConfig{WorkingDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			ids := &countingRejectedIDs{}
			// No scheduler loop reads this runtime's wake channel, so a requested
			// scheduling pass stays visible in it.
			runtime := &sessionRuntime{ctx: s.ctx, cancel: func() {}, id: s.session.id, files: s.session.files, limits: s.session.limits, workLimits: s.session.workLimits,
				delivery: s.session.delivery, ids: identity.Allocators{Session: ids, Tool: ids}, wake: make(chan struct{}, 1), changed: make(chan struct{}), agentIndex: make(map[string]*Session), done: make(chan struct{})}
			runtime.runningSubagents = runtime.workLimits.MaxSubagentTasks
			h := &OperationHandle{done: make(chan struct{})}
			instruction := "queued"
			a := &Session{started: true, id: "child", session: runtime, ctx: s.ctx, parentID: "unregistered-parent", preparedDefinition: s.preparedDefinition, pending: []pendingOperation{{operation: Operation{Input: &UserMessage{Text: instruction}, Urgency: messaging.Urgent}, handle: h, bytes: len(instruction)}}, pendingBytes: len(instruction)}
			if completed {
				a.completions = []completion{{id: "tool", kind: work.ToolKind, status: work.Completed, text: "done"}}
			}
			runtime.scheduleAgent(a)
			a.workers.Wait()
			if ids.calls != 0 || a.failed || len(a.pending) != 1 {
				t.Fatalf("blocked agent allocated or failed: calls=%d failed=%v pending=%d", ids.calls, a.failed, len(a.pending))
			}
			if completed && (len(a.completions) != 0 || !a.continuation || len(a.history.nodes) != 1) {
				t.Fatal("completion not retained in history for later continuation")
			}
			if len(runtime.wake) != 0 {
				t.Fatal("agent blocked on capacity requested another scheduling pass")
			}
			runtime.mu.Lock()
			runtime.runningSubagents = 0
			runtime.ids = identity.New(nil, false)
			runtime.mu.Unlock()
			runtime.scheduleAgent(a)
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
		a.pending = append(a.pending, pendingOperation{operation: Operation{Input: &UserMessage{Text: msg}, Urgency: u}, handle: &OperationHandle{}, bytes: 1})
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
			if p.operation.Input.Text != tc.want[i] {
				t.Fatalf("batch[%d]=%s want %s", i, p.operation.Input.Text, tc.want[i])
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
			a := &Session{session: s, ctx: b.Context()}
			s.root = a
			s.agents = []*Session{a}
			for range n {
				a.history.appendMessage(model.NewMessage(model.MessageInput{Role: model.User, Text: "hello"}))
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := a.WaitIdle(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
