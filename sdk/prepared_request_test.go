package sdk_test

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"

	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type countingModel struct {
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (*countingModel) ModelID() string { return "test" }

func (*countingModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{}, nil
}
func (m *countingModel) CountInputTokens(ctx context.Context, r model.Request) (model.TokenCount, error) {
	call := m.calls.Add(1)
	if m.entered != nil {
		if call == 1 {
			close(m.entered)
		}
		select {
		case <-m.release:
		case <-ctx.Done():
			return model.TokenCount{}, ctx.Err()
		}
	}
	return model.TokenCount{Known: true, Tokens: 0, Provider: "test", Source: "counting_endpoint"}, nil
}
func TestPreparedRequestCacheAndIsolation(t *testing.T) {
	m := &countingModel{}
	req := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "original"})}})
	p, err := sdk.NewPreparedRequest(m, req)
	if err != nil {
		t.Fatal(err)
	}
	editable := req.Input()
	editable.Messages[0] = model.NewMessage(model.MessageInput{Role: model.User, Text: "changed"})
	copy := p.Request().Input()
	copy.Messages[0] = model.NewMessage(model.MessageInput{Role: model.User, Text: "changed again"})
	if p.Request().Messages().At(0).Text() != "original" {
		t.Fatal("request aliases caller")
	}
	if p.CachedTokenCount().Known {
		t.Fatal("unknown count treated as zero")
	}
	for range 2 {
		count, err := p.TokenCount(context.Background())
		if err != nil || !count.Known || count.Tokens != 0 {
			t.Fatalf("count: %+v %v", count, err)
		}
	}
	if m.calls.Load() != 1 {
		t.Fatal("cache miss")
	}
}
func TestPreparedRequestSharedCountAndWaitCancellation(t *testing.T) {
	ctx, cancelAttempt := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelAttempt()
	m := &countingModel{entered: make(chan struct{}), release: make(chan struct{})}
	p, err := sdk.NewPreparedRequest(m, model.NewRequest(model.RequestInput{}))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := p.TokenCount(ctx); done <- err }()
	select {
	case <-m.entered:
	case <-ctx.Done():
		t.Fatal("counting attempt did not start")
	}
	waitCtx := &countWaitContext{Context: ctx, waiting: make(chan struct{})}
	joined := make(chan error, 1)
	go func() {
		count, err := p.TokenCount(waitCtx)
		if err == nil && (!count.Known || count.Tokens != 0) {
			err = errors.New("joined waiter lost explicit zero")
		}
		joined <- err
	}()
	select {
	case <-waitCtx.waiting:
	case <-ctx.Done():
		t.Fatal("concurrent waiter did not begin waiting")
	}
	if m.calls.Load() != 1 {
		t.Fatal("concurrent waiter started another native request")
	}
	canceled, cancelWaiter := context.WithCancel(ctx)
	defer cancelWaiter()
	canceledWaiter := &countWaitContext{Context: canceled, waiting: make(chan struct{})}
	left := make(chan error, 1)
	go func() { _, err := p.TokenCount(canceledWaiter); left <- err }()
	awaitSignal(t, canceledWaiter.waiting, "cancelable counting waiter")
	cancelWaiter()
	if err := awaitError(t, left, "canceled counting waiter"); !errors.Is(err, context.Canceled) {
		t.Fatalf("joined waiter cancellation: %v", err)
	}
	select {
	case err := <-done:
		t.Fatalf("waiter canceled the shared counting attempt: %v", err)
	default:
	}
	close(m.release)
	if err := awaitError(t, done, "original counting attempt"); err != nil {
		t.Fatal(err)
	}
	if err := awaitError(t, joined, "remaining counting waiter"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.TokenCount(context.Background()); err != nil || m.calls.Load() != 1 {
		t.Fatal("count not shared")
	}
}

type countWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *countWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

type uncountableModel struct{}

func (uncountableModel) ModelID() string { return "test" }

func (uncountableModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{}, nil
}
func TestPreparedRequestUnsupported(t *testing.T) {
	p, err := sdk.NewPreparedRequest(uncountableModel{}, model.NewRequest(model.RequestInput{}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.TokenCount(context.Background()); !errors.Is(err, model.ErrTokenCountingUnsupported) {
		t.Fatal(err)
	}
	if p.CachedTokenCount().Known {
		t.Fatal("unsupported count became known")
	}
}

func TestPreparedRequestNestedOwnershipAndNumbers(t *testing.T) {
	native := model.NewReplay("provider", "model", "endpoint", []model.JSON{model.NewJSON([]byte(`{"signature":"opaque"}`))})
	args := json.RawMessage(`{"value":9007199254740993}`)
	parameters := map[string]any{"type": "object", "required": []any{"value"}, "properties": map[string]any{"value": map[string]any{"type": "integer", "minimum": int64(9007199254740993)}}}
	definition, err := model.NewToolDefinition(model.ToolDefinitionInput{Name: "echo", Parameters: parameters})
	if err != nil {
		t.Fatal(err)
	}
	request := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, Reasoning: []string{"summary"}, Replay: native, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "call", Name: "echo", Arguments: args})}})}, Tools: []model.ToolDefinition{definition}})
	prepared, err := sdk.NewPreparedRequest(uncountableModel{}, request)
	if err != nil {
		t.Fatal(err)
	}
	args[0] = '['
	parameters["required"].([]any)[0] = "changed"
	parameters["properties"].(map[string]any)["value"].(map[string]any)["minimum"] = int64(0)
	inspection := prepared.Request().Input()
	message := inspection.Messages[0].Input()
	message.Reasoning[0] = "changed inspection"
	call := message.ToolCalls[0].Input()
	call.Arguments[0] = '['
	message.ToolCalls[0] = model.NewToolCall(call)
	inspection.Messages[0] = model.NewMessage(message)
	schema := inspection.Tools[0].Input()
	schema.Parameters["required"].([]any)[0] = "changed inspection"
	schema.Parameters["properties"].(map[string]any)["value"].(map[string]any)["minimum"] = int64(0)
	retained := prepared.Request()
	if retained.Messages().At(0).Reasoning().At(0) != "summary" || retained.Messages().At(0).ToolCalls().At(0).Arguments().String() != `{"value":9007199254740993}` || !retained.Messages().At(0).Replay().Equal(native) {
		t.Fatal("request inputs changed retained state")
	}
	decoded := retained.Tools().At(0).Input()
	if decoded.Parameters["required"].([]any)[0] != "value" {
		t.Fatal("schema slice aliases caller")
	}
	number, ok := decoded.Parameters["properties"].(map[string]any)["value"].(map[string]any)["minimum"].(json.Number)
	if !ok || number.String() != "9007199254740993" {
		t.Fatalf("schema numeric precision: %v", decoded.Parameters)
	}
}

type retryCountingModel struct {
	attempt func(context.Context) (model.TokenCount, error)
}

func (retryCountingModel) ModelID() string { return "test" }

func (m retryCountingModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{}, nil
}
func (m retryCountingModel) CountInputTokens(ctx context.Context, _ model.Request) (model.TokenCount, error) {
	return m.attempt(ctx)
}

func TestPreparedRequestRetriesFailedCountingAttempts(t *testing.T) {
	failure := errors.New("counting service unavailable")
	for _, mode := range []string{"service error", "initiator cancellation"} {
		t.Run(mode, func(t *testing.T) {
			entered := make(chan struct{})
			var attempts atomic.Int32
			m := retryCountingModel{attempt: func(ctx context.Context) (model.TokenCount, error) {
				if attempts.Add(1) == 1 {
					close(entered)
					if mode == "initiator cancellation" {
						<-ctx.Done()
						return model.TokenCount{}, ctx.Err()
					}
					return model.TokenCount{}, failure
				}
				return model.TokenCount{Known: true, Tokens: 37, Provider: "test"}, nil
			}}
			p, err := sdk.NewPreparedRequest(m, model.NewRequest(model.RequestInput{}))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := p.TokenCount(ctx); done <- err }()
			awaitSignal(t, entered, "initial counting attempt")
			want := failure
			if mode == "initiator cancellation" {
				cancel()
				want = context.Canceled
			}
			if err := awaitError(t, done, "failed count completion"); !errors.Is(err, want) {
				t.Fatalf("first attempt: %v", err)
			}
			if p.CachedTokenCount().Known {
				t.Fatal("failed counting attempt populated cache")
			}
			for range 2 {
				count, err := p.TokenCount(context.Background())
				if err != nil || !count.Known || count.Tokens != 37 {
					t.Fatalf("retry/cache: %+v %v", count, err)
				}
			}
			if attempts.Load() != 2 {
				t.Fatalf("counting attempts: %d", attempts.Load())
			}
		})
	}
}
