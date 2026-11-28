package resourceprobe

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/messaging"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestFakeValidatesPendingResultAndRejectsExtraCall(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		m := &fakeModel{identity: "probe-fake", toolBytes: 4096}
		definition, definitionErr := model.NewToolDefinition(model.ToolDefinitionInput{Name: "bench_echo"})
		if definitionErr != nil {
			t.Fatal(definitionErr)
		}
		r := model.NewRequest(model.RequestInput{SystemPrompt: "Resource probe for probe-fake", Tools: []model.ToolDefinition{definition}, Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "probe round 0"})}})
		response, err := m.Generate(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		payload := tool.Text("tool round 0:" + string(make([]byte, 4083)))
		if !corrupt {
			payload = tool.Text("tool round 0:" + strings.Repeat("x", 4083))
		}
		input := r.Input()
		input.Messages = append(input.Messages, response.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "probe-fake-call-0", Data: json.RawMessage(payload)})}}))
		r = model.NewRequest(input)
		_, err = m.Generate(context.Background(), r)
		if corrupt && err == nil {
			t.Fatal("corrupt pending result accepted")
		}
		if !corrupt {
			if err != nil {
				t.Fatal(err)
			}
			if _, err = m.Generate(context.Background(), r); err == nil {
				t.Fatal("extra completion accepted")
			}
		}
	}
}

func TestFakeWorkerHasNoHTTPObjects(t *testing.T) {
	w, err := NewWorker(t.Context(), WorkerConfig{Provider: "fake", Mode: "disabled", Agents: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close(context.Background())
	if w.client != nil || w.transport != nil {
		t.Fatal("fake created HTTP machinery")
	}
	if _, err := NewWorker(t.Context(), WorkerConfig{Provider: "fake", Mode: "disabled", Agents: 1, Fixture: "http://127.0.0.1:1"}); err == nil {
		t.Fatal("fake fixture accepted")
	}
}

type closingBody struct{ closed int }

func (b *closingBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b *closingBody) Close() error             { b.closed++; return nil }
func TestRequestGateCancellationClosesOwnedBody(t *testing.T) {
	for _, atGate := range []bool{false, true} {
		deadline, stop := context.WithTimeout(t.Context(), 5*time.Second)
		defer stop()
		ctx, cancel := context.WithCancel(deadline)
		defer cancel()
		body := &closingBody{}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/v1/responses", body)
		if err != nil {
			t.Fatal(err)
		}
		w := &Worker{requestGate: make(chan struct{}), requestBlocked: make(chan struct{})}
		w.requestRemaining.Store(1)
		result := make(chan error, 1)
		if !atGate {
			cancel()
		}
		go func() { _, err := (&workerTransport{worker: w}).RoundTrip(request); result <- err }()
		if atGate {
			select {
			case <-w.requestBlocked:
			case <-deadline.Done():
				t.Fatal("request gate not reached")
			}
			cancel()
		}
		select {
		case err := <-result:
			if err == nil {
				t.Fatal("canceled request accepted")
			}
		case <-deadline.Done():
			t.Fatal("request did not exit after cancellation")
		}
		if body.closed != 1 {
			t.Fatalf("body close calls=%d", body.closed)
		}
	}
}

type delayedConsume struct {
	messaging.Agent
	entered, release chan struct{}
	failure          error
}

func (a delayedConsume) Consume(ctx context.Context, _ messaging.ReadOptions, _ messaging.Handler) (int, error) {
	select {
	case a.entered <- struct{}{}:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	select {
	case <-a.release:
		return 0, a.failure
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}
func TestInitialReconciliationWaitsForCompletion(t *testing.T) {
	for _, failure := range []error{nil, errors.New("fixture failure")} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		delegate := delayedConsume{entered: make(chan struct{}, 2), release: make(chan struct{}), failure: failure}
		a := &trackedAgent{Agent: delegate, broker: &trackedBroker{}, initialDone: make(chan struct{})}
		done := make(chan struct{})
		go func() { defer close(done); _, _ = a.Consume(ctx, messaging.ReadOptions{}, nil) }()
		select {
		case <-delegate.entered:
		case <-ctx.Done():
			t.Fatal("consume not entered")
		}
		select {
		case <-a.initialDone:
			t.Fatal("ready before reconciliation finished")
		default:
		}
		canceled, stop := context.WithCancel(ctx)
		stop()
		if err := a.waitInitial(canceled); !errors.Is(err, context.Canceled) {
			t.Fatalf("wait cancellation %v", err)
		}
		close(delegate.release)
		if err := a.waitInitial(ctx); !errors.Is(err, failure) {
			t.Fatalf("readiness error=%v want=%v", err, failure)
		}
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("consume not joined")
		}
		_, _ = a.Consume(ctx, messaging.ReadOptions{}, nil)
		if a.broker.consume.Load() != 2 {
			t.Fatal("consume counter lost")
		}
	}
}
