package model_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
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
	p, err := model.NewPreparedRequest(m, req)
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
	p, err := model.NewPreparedRequest(m, model.NewRequest(model.RequestInput{}))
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
	awaitPrepared(t, canceledWaiter.waiting, "cancelable counting waiter")
	cancelWaiter()
	if err := awaitPrepared(t, left, "canceled counting waiter"); !errors.Is(err, context.Canceled) {
		t.Fatalf("joined waiter cancellation: %v", err)
	}
	select {
	case err := <-done:
		t.Fatalf("waiter canceled the shared counting attempt: %v", err)
	default:
	}
	close(m.release)
	if err := awaitPrepared(t, done, "original counting attempt"); err != nil {
		t.Fatal(err)
	}
	if err := awaitPrepared(t, joined, "remaining counting waiter"); err != nil {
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
	p, err := model.NewPreparedRequest(uncountableModel{}, model.NewRequest(model.RequestInput{}))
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
	prepared, err := model.NewPreparedRequest(uncountableModel{}, request)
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
			p, err := model.NewPreparedRequest(m, model.NewRequest(model.RequestInput{}))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := p.TokenCount(ctx); done <- err }()
			awaitPrepared(t, entered, "initial counting attempt")
			want := failure
			if mode == "initiator cancellation" {
				cancel()
				want = context.Canceled
			}
			if err := awaitPrepared(t, done, "failed count completion"); !errors.Is(err, want) {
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

func awaitPrepared[T any](t *testing.T, result <-chan T, label string) T {
	t.Helper()
	select {
	case value := <-result:
		return value
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
		var zero T
		return zero
	}
}

type gatedAccountingCounter struct {
	uncountableModel
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (m *gatedAccountingCounter) CountInputTokens(ctx context.Context, _ model.Request) (model.TokenCount, error) {
	if m.calls.Add(1) == 1 {
		close(m.entered)
	}
	select {
	case <-m.release:
		return model.TokenCount{Known: true, Tokens: 11, Source: "counting_endpoint"}, nil
	case <-ctx.Done():
		return model.TokenCount{}, ctx.Err()
	}
}

func TestReportedInputCountWinsOverPendingPreflight(t *testing.T) {
	for _, test := range []struct {
		name   string
		report model.TokenCount
	}{
		{name: "empty source", report: model.TokenCount{Known: true, Tokens: 23}},
		{name: "custom source", report: model.TokenCount{Known: true, Tokens: 23, Source: "custom_native_usage"}},
		{name: "built-in source", report: model.TokenCount{Known: true, Tokens: 23, Source: "reported_usage"}},
		{name: "explicit zero", report: model.TokenCount{Known: true, Tokens: 0}},
		{name: "unknown", report: model.TokenCount{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			counter := &gatedAccountingCounter{entered: make(chan struct{}), release: make(chan struct{})}
			prepared, err := model.NewPreparedRequest(counter, model.NewRequest(model.RequestInput{}))
			if err != nil {
				t.Fatal(err)
			}
			type outcome struct {
				count model.TokenCount
				err   error
			}
			finished := make(chan outcome, 1)
			go func() {
				count, err := prepared.TokenCount(ctx)
				finished <- outcome{count, err}
			}()
			select {
			case <-counter.entered:
			case <-ctx.Done():
				t.Fatal("preflight did not start")
			}
			prepared.RecordTokenCount(&test.report)
			close(counter.release)
			want := test.report
			if !want.Known {
				want = model.TokenCount{Known: true, Tokens: 11, Source: "counting_endpoint"}
			}
			select {
			case result := <-finished:
				if result.err != nil || result.count != want {
					t.Errorf("pending count = %+v, %v; want %+v", result.count, result.err, want)
				}
			case <-ctx.Done():
				t.Fatal("preflight did not finish")
			}
			if got := prepared.CachedTokenCount(); got != want {
				t.Errorf("cached count = %+v; want %+v", got, want)
			}
			if got, err := prepared.TokenCount(ctx); err != nil || got != want || counter.calls.Load() != 1 {
				t.Errorf("cached lookup = %+v, %v; native calls = %d", got, err, counter.calls.Load())
			}
		})
	}
}

func TestToolResultDataLength(t *testing.T) {
	for _, raw := range [][]byte{nil, {}, []byte("null"), []byte(`{"text":"hello\n中文"}`), []byte(" {\"value\":1} "), []byte("broken\xff")} {
		expected := len(raw)
		result := model.NewToolResult(model.ToolResultInput{CallID: "call", Data: raw})
		if len(raw) > 0 {
			raw[0] = '!'
		}
		for _, copy := range []model.ToolResult{result, result.WithCorrelation("native", "echo"), model.NewToolResult(result.Input())} {
			if copy.DataLen() != expected || copy.Data().Len() != expected {
				t.Fatalf("wrong length for %q: %d want %d", copy.Data().String(), copy.DataLen(), expected)
			}
		}
	}
	var result model.ToolResult
	if err := json.Unmarshal([]byte(`{"call_id":"c","name":"echo","data":{"text":"x"}}`), &result); err != nil {
		t.Fatal(err)
	}
	if result.DataLen() != len(`{"text":"x"}`) {
		t.Fatal("unmarshal lost data length")
	}
	if (model.ToolResult{}).DataLen() != 0 {
		t.Fatal("zero value has nonzero length")
	}
}

type projectionConfig string

func (projectionConfig) ProviderID() string { return "test projection" }

type projectionClient struct {
	selections map[projectionConfig]*projectionModel
}

func (projectionClient) ProviderID() string { return projectionConfig("").ProviderID() }
func (c projectionClient) SelectModel(config model.Config) (model.Model, error) {
	return c.selections[config.(projectionConfig)], nil
}

type projectionModel struct {
	suffix      string
	projections int
	counted     model.Request
	generated   []model.Request
}

func (*projectionModel) ModelID() string { return "shared model name" }
func (m *projectionModel) ToolHooks() model.ToolHooks {
	suffix := m.suffix
	return model.ToolHooks{
		ProjectToolRequest: func(_ context.Context, r model.Request) (model.ToolRequestProjection, error) {
			m.projections++
			if r.SystemPrompt() == "invalid" {
				return model.ToolRequestProjection{}, errors.New("invalid projection")
			}
			in := r.Input()
			in.SystemPrompt += suffix
			return model.ToolRequestProjection{Request: model.NewRequest(in), RestartedPrefix: true}, nil
		},
	}
}

func (m *projectionModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	m.generated = append(m.generated, r)
	return model.Response{}, nil
}

func (m *projectionModel) CountInputTokens(_ context.Context, r model.Request) (model.TokenCount, error) {
	m.counted = r
	return model.TokenCount{Known: true, Tokens: 17}, nil
}

func TestSelectedToolProjectionIsScopedAndFrozen(t *testing.T) {
	first, second := &projectionModel{suffix: " A"}, &projectionModel{suffix: " B"}
	clients, err := model.NewClientSet(map[string]model.Client{"adapter": projectionClient{
		selections: map[projectionConfig]*projectionModel{"one": first, "two": second},
	}})
	if err != nil {
		t.Fatal(err)
	}
	req := model.NewRequest(model.RequestInput{SystemPrompt: "base"})
	for _, tc := range []struct {
		name   projectionConfig
		model  *projectionModel
		prompt string
	}{
		{"one", first, "base A"}, {"two", second, "base B"},
	} {
		bound, err := clients.SelectModel("adapter", tc.name)
		if err != nil {
			t.Fatal(err)
		}
		tc.model.suffix = " changed after selection"
		if _, err := model.PrepareRequest(t.Context(), bound, model.NewRequest(model.RequestInput{SystemPrompt: "invalid"}), false); err == nil {
			t.Fatal("invalid projection accepted")
		}
		prepared, err := model.PrepareRequest(t.Context(), bound, req, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := prepared.TokenCount(t.Context()); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := bound.Generate(t.Context(), prepared.Request()); err != nil {
				t.Fatal(err)
			}
		}
		if tc.model.projections != 2 || !tc.model.counted.Equal(prepared.Request()) ||
			prepared.Request().SystemPrompt() != tc.prompt || len(tc.model.generated) != 2 {
			t.Fatalf("invalid projection for %q", tc.name)
		}
		for _, generated := range tc.model.generated {
			if !generated.Equal(tc.model.counted) {
				t.Fatal("repeat dispatch did not reuse the counted request")
			}
		}
		if restarted, _ := prepared.ToolPrefixRestart(); !restarted {
			t.Fatal("lost the request's restart outcome")
		}
	}
	if req.SystemPrompt() != "base" {
		t.Fatal("projection changed the original request")
	}
}
