package sdk

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/internal/background"
	"github.com/tfukaza/zenloop/sdk/internal/lifecycle"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/work"
)

type unreadInbox struct{ messaging.Agent }

// The scheduler and idle waits share schedulableLocked, so its rule is fixed
// here case by case: what is queued, who may run it, and what blocks progress.
func TestSchedulableLocked(t *testing.T) {
	input, update := "queued", &AgentUpdate{}
	queueInput := func(a *Session) {
		a.delivery.pending = append(a.delivery.pending, pendingOperation{operation: Operation{Input: &UserMessage{Text: input}, Urgency: messaging.Urgent}})
	}
	queueUpdate := func(a *Session) {
		a.delivery.pending = append(a.delivery.pending, pendingOperation{operation: Operation{Update: update, Urgency: messaging.Urgent}})
	}
	complete := func(a *Session) { a.delivery.completions = []background.Completion{{ID: "work"}} }
	unread := func(a *Session) { a.delivery.inbox, a.delivery.inboxVersion = unreadInbox{}, 1 }
	unstarted := func(a *Session) { a.state, a.currentTask = lifecycle.Unassigned, nil }
	root := func(a *Session) { a.state, a.currentTask, a.parentID = lifecycle.Unassigned, nil, "" }
	failed := func(a *Session) { a.state = lifecycle.Failed }
	stopped := func(a *Session) { a.state = lifecycle.Stopped }
	invalid := func(a *Session) {
		a.conversation.history.appendEntry(ContextMessage{ID: "orphan", Message: model.NewMessage(model.MessageInput{Role: model.Tool})})
	}
	unrecordable := func(a *Session) { a.delivery.unrecordable = true }
	closed := func(a *Session) { a.state = lifecycle.Closed }
	deleting := func(a *Session) { a.state = lifecycle.Deleting }
	for _, test := range []struct {
		name  string
		state []func(*Session)
		want  bool
	}{
		{"nothing queued", nil, false},
		{"input", []func(*Session){queueInput}, true},
		{"input for a stopped agent", []func(*Session){queueInput, stopped}, false},
		{"input for a failed agent", []func(*Session){queueInput, failed}, false},
		{"input with an invalid conversation is still taken, to be rejected", []func(*Session){queueInput, invalid}, true},
		{"configuration first for an unstarted child", []func(*Session){queueUpdate, unstarted}, true},
		{"configuration first for a stopped agent", []func(*Session){queueUpdate, stopped}, true},
		{"configuration first for a failed agent", []func(*Session){queueUpdate, failed}, false},
		{"completion", []func(*Session){complete}, true},
		{"completion for a failed agent", []func(*Session){complete, failed}, true},
		{"completion for a stopped agent", []func(*Session){complete, stopped}, true},
		{"completion for an unstarted child", []func(*Session){complete, unstarted}, false},
		{"completion with an invalid conversation", []func(*Session){complete, invalid}, false},
		{"completion whose recording already failed", []func(*Session){complete, failed, unrecordable}, false},
		{"unread message", []func(*Session){unread}, true},
		{"unread message for an unstarted child", []func(*Session){unread, unstarted}, false},
		{"unread message for a root that never started", []func(*Session){unread, root}, true},
		{"unread message for a stopped agent", []func(*Session){unread, stopped}, false},
		{"unread message for a failed agent", []func(*Session){unread, failed}, false},
		{"unread message with an invalid conversation", []func(*Session){unread, invalid}, false},
		{"closed agent", []func(*Session){queueInput, complete, closed}, false},
		{"deleting agent", []func(*Session){queueInput, complete, deleting}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			a := newNode(&sessionRuntime{ctx: t.Context()}, "parent", "", t.Context())
			a.state, a.currentTask = lifecycle.Open, &sessionTask{}
			for _, apply := range test.state {
				apply(a)
			}
			if got := a.schedulableLocked(); got != test.want {
				t.Fatalf("schedulable = %v, want %v", got, test.want)
			}
		})
	}
	t.Run("closed session", func(t *testing.T) {
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		a := newNode(&sessionRuntime{ctx: ended}, "parent", "", t.Context())
		a.state, a.currentTask = lifecycle.Open, &sessionTask{}
		queueInput(a)
		if a.schedulableLocked() {
			t.Fatal("agent of a closed session is schedulable")
		}
	})
}

// Work queued behind an interrupted task or a failed recording is rejected
// with the agent's ending when the agent has ended, including in the moment
// after the backend context ended and before the close has marked the session.
func TestInterruptionReason(t *testing.T) {
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for _, test := range []struct {
		name    string
		session context.Context
		state   func(*Session)
		want    error
	}{
		{"open agent", t.Context(), func(*Session) {}, ErrAgentFailed},
		{"backend ended before the close ran", ended, func(*Session) {}, ErrSessionClosed},
		{"closed agent", t.Context(), func(a *Session) { a.state = lifecycle.Closed }, ErrSessionClosed},
		{"deleted agent", ended, func(a *Session) { a.state = lifecycle.Deleting }, ErrAgentDeleted},
	} {
		t.Run(test.name, func(t *testing.T) {
			a := newNode(&sessionRuntime{ctx: test.session}, "", "", test.session)
			test.state(a)
			if got := a.interruptionLocked(); got != test.want {
				t.Fatalf("got %v, want %v", got, test.want)
			}
		})
	}
}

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
		if err := replaceTranscriptWriter(s, closedTranscriptWriter{}); err != nil {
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
		if err = h.Wait(ctx); err != nil {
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
	if _, err := s.StartRunForTest(UserMessage{Text: "reject"}); err != ErrAgentFailed {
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

	if err := replaceTranscriptWriter(s, closedTranscriptWriter{}); err != nil {
		t.Fatal(err)
	}
	if _, err := sender.Send(ctx, s.ID(), messaging.Outgoing{Body: "retain"}); err != nil {
		t.Fatal(err)
	}
	_, err = s.DeliverPending(ctx)
	if err == nil {
		t.Fatal("expected transcript failure")
	}
	messages, err := s.delivery.inbox.Peek(ctx, messaging.ReadOptions{MaxMessages: 4, MaxBytes: 1000})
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

func TestTakeOperationsOrdering(t *testing.T) {
	a := &Session{runtime: &sessionRuntime{limits: QueueLimits{BatchSize: 2}}}
	for i, u := range []messaging.Urgency{messaging.Normal, messaging.Urgent, messaging.Normal, messaging.Urgent, messaging.Urgent} {
		msg := fmt.Sprint(i)
		a.delivery.pending = append(a.delivery.pending, pendingOperation{operation: Operation{Input: &UserMessage{Text: msg}, Urgency: u}, handle: &OperationHandle{}, bytes: 1})
		a.delivery.pendingBytes++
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
		if a.delivery.pendingBytes != len(a.delivery.pending) {
			t.Fatalf("byte accounting=%d pending=%d", a.delivery.pendingBytes, len(a.delivery.pending))
		}
	}
}

func BenchmarkUrgentBoundaryNormalQueue(b *testing.B) {
	for _, n := range []int{0, 100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			a := &Session{runtime: &sessionRuntime{limits: QueueLimits{BatchSize: 32}}}
			for range n {
				a.delivery.pending = append(a.delivery.pending, pendingOperation{operation: Operation{Urgency: messaging.Normal}, handle: &OperationHandle{}})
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
			s := &sessionRuntime{ctx: b.Context()}
			a := newNode(s, "", "", b.Context())
			s.root = a
			s.agents = []*Session{a}
			for range n {
				a.conversation.history.appendMessage(model.NewMessage(model.MessageInput{Role: model.User, Text: "hello"}))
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

func TestClaimRemovesQueuedMessageBeforeApplication(t *testing.T) {
	text := "pending"
	handle := &OperationHandle{id: "operation", done: make(chan struct{})}
	s := &sessionRuntime{limits: QueueLimits{BatchSize: 1}}
	a := &Session{runtime: s, delivery: agentDelivery{pendingBytes: len(text), pending: []pendingOperation{{operation: Operation{Input: &UserMessage{Text: text}, Urgency: messaging.Normal}, handle: handle, bytes: len(text)}}}}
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
