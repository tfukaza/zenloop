package sdk

import (
	"context"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/model"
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
			h, err := s.Submit(ctx, Operation{Message: &text, Urgency: messaging.Normal})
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
		if outcome.Status != TaskFailed || outcome.Err == nil || outcome.Result.ModelCalls != 1 || outcome.Result.Text != "" {
			t.Fatalf("flush failure outcome: %+v", outcome)
		}
	case <-ctx.Done():
		t.Fatal("task did not resolve after flush failure")
	}
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := StartTaskForTest(s, "reject"); err != ErrAgentFailed {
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
	if _, err := sender.Publish(ctx, s.Inbox(), messaging.Outgoing{Body: "retain"}); err != nil {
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

func TestSessionCloseAfterBrokerClose(t *testing.T) {
	b, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{MaxAgents: 1, MaxChannels: 32, MaxPendingMessages: 1, MaxPendingBytes: 100, MaxInboxMessages: 1, MaxInboxBytes: 100, MaxMessageBytes: 100}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: noInference{t}}}, SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: t.TempDir(), Messaging: b, Delivery: DeliveryConfig{DisableIdleWakeup: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()); _ = b.Close(context.Background()) })
	if err = b.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = s.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStartRejectsPendingQueueBeforeScheduling(t *testing.T) {
	s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: noInference{t}}}, SessionConfig{WorkingDir: t.TempDir(), QueueLimits: QueueLimits{BatchSize: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	// Set up the reachable interval between queue admission and its scheduler wake.
	text := "older input"
	h := &OperationHandle{done: make(chan struct{})}
	s.mu.Lock()
	s.pending = []pendingOperation{{operation: Operation{Message: &text, Urgency: messaging.Urgent}, handle: h, bytes: len(text)}}
	s.pendingBytes = len(text)
	s.mu.Unlock()
	if _, err = StartTaskForTest(s, "must belong to returned task"); err != ErrBusy {
		t.Fatalf("start with pending queue: %v", err)
	}
	s.Cancel()
	if _, err = h.Wait(t.Context()); err != ErrSessionClosed {
		t.Fatalf("pending handle: %v", err)
	}
}
