package openai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

type requestTransport func(*http.Request) (*http.Response, error)

func (f requestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const completeReply = `{"id":"response","status":"completed","output":[],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`

func requestReply(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"request-test"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

func requestJSON(t *testing.T, data []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestOpenAIEmptyRequestWireShapes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request model.Request
		extra   string
	}{
		{"no messages or tools", model.NewRequest(model.RequestInput{}), `{}`},
		{"nil schema", model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User})}, Tools: []model.ToolDefinition{testToolDefinition(model.ToolDefinitionInput{Name: "echo"})}}), `{"input":[{"content":"","role":"user"}],"tools":[{"strict":false,"name":"echo","description":"","type":"function"}]}`},
		{"empty schema", model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User})}, Tools: []model.ToolDefinition{testToolDefinition(model.ToolDefinitionInput{Name: "echo", Parameters: map[string]any{}})}}), `{"input":[{"content":"","role":"user"}],"tools":[{"strict":false,"parameters":{},"name":"echo","description":"","type":"function"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, count := range []bool{false, true} {
				var received []byte
				client := &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
					if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer test-key" || r.Header.Get("Content-Type") != "application/json" {
						t.Error("method, authentication, or JSON content type changed")
					}
					path := "/api/v1/responses"
					if count {
						path += "/input_tokens"
					}
					if r.URL.Host != "example.invalid" || r.URL.Path != path {
						t.Errorf("custom endpoint changed: %s", r.URL)
					}
					defer r.Body.Close()
					var err error
					received, err = io.ReadAll(r.Body)
					if err != nil {
						return nil, err
					}
					body := completeReply
					if count {
						body = `{"input_tokens":0}`
					}
					return requestReply(r, http.StatusOK, body), nil
				})}
				m, err := bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "test-key"), BaseURL: "https://example.invalid/api/v1", HTTPClient: client}, openai.ModelConfig{Model: "fake"})
				if err != nil {
					t.Fatal(err)
				}
				want := requestJSON(t, []byte(`{"model":"fake","instructions":"","parallel_tool_calls":true}`)).(map[string]any)
				if count {
					_, err = m.CountInputTokens(context.Background(), tc.request)
				} else {
					want["max_output_tokens"] = json.Number("4096")
					want["store"] = false
					want["include"] = []any{"reasoning.encrypted_content"}
					_, err = m.Generate(context.Background(), tc.request)
				}
				if err != nil {
					t.Fatal(err)
				}
				for key, value := range requestJSON(t, []byte(tc.extra)).(map[string]any) {
					want[key] = value
				}
				if got := requestJSON(t, received); !reflect.DeepEqual(got, want) {
					t.Fatalf("count=%t: got %s; want %+v", count, received, want)
				}
			}
		})
	}
}

func TestOpenAICountingOptionsStayFrozenAndScoped(t *testing.T) {
	var received []byte
	options := openai.Options{
		Reasoning: &openai.ReasoningOptions{Summary: "auto"},
		Text:      &openai.TextOptions{Verbosity: "low"}, ParallelToolCalls: new(bool),
		ToolChoice:  &openai.ToolChoice{Type: "function", Name: "echo"},
		Temperature: new(float64), ServiceTier: "flex", PromptCacheKey: "cache",
		ExtraBody: map[string]json.RawMessage{"reasoning": json.RawMessage(`{"future":{"number":9007199254740993}}`), "truncation": json.RawMessage(`"disabled"`), "generation_extension": json.RawMessage(`true`)},
	}
	client := &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var err error
		received, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		return requestReply(r, http.StatusOK, `{"input_tokens":42}`), nil
	})}
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "test-key"), HTTPClient: client}, openai.ModelConfig{Model: "fake", Options: options, ReasoningEffort: "high"})
	if err != nil {
		t.Fatal(err)
	}
	options.Reasoning.Summary = "changed"
	*options.ParallelToolCalls = true
	options.Text.Verbosity = "high"
	options.ToolChoice.Name = "changed"
	options.ExtraBody["reasoning"][0] = '['
	count, err := m.CountInputTokens(context.Background(), model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})}, Tools: []model.ToolDefinition{testToolDefinition(model.ToolDefinitionInput{Name: "echo", Parameters: map[string]any{"type": "object", "default": int64(9007199254740993)}})}}))
	if err != nil || !count.Known || count.Tokens != 42 {
		t.Fatalf("count: %+v, %v", count, err)
	}
	want := `{"model":"fake","instructions":"","parallel_tool_calls":false,"reasoning":{"effort":"high","summary":"auto","future":{"number":9007199254740993}},"text":{"verbosity":"low"},"tool_choice":{"type":"function","name":"echo"},"truncation":"disabled","input":[{"role":"user","content":"question"}],"tools":[{"type":"function","name":"echo","description":"","strict":false,"parameters":{"type":"object","default":9007199254740993}}]}`
	if !reflect.DeepEqual(requestJSON(t, received), requestJSON(t, []byte(want))) {
		t.Fatalf("counting request changed: %s", received)
	}
}

func TestOpenAILargeNativeReplayRetainsPhaseAndNumberLexemes(t *testing.T) {
	cipher := strings.Repeat("opaque-signature-", 8192)
	native := fmt.Sprintf(`[{"type":"reasoning","id":"reasoning","summary":[],"encrypted_content":%q,"future":{"precise":9007199254740993,"exponent":1.2300e+09,"blank":"","array":[]}},{"type":"message","id":"message","role":"assistant","phase":"commentary","status":"completed","content":[{"type":"output_text","text":"<tag> 茶","annotations":[]}]},{"type":"function_call","call_id":"empty","name":"echo","arguments":"{}","status":"completed"},{"type":"function_call","call_id":"error","name":"echo","arguments":"{}","status":"completed"}]`, cipher)
	firstReply := `{"id":"seed","status":"completed","output":` + native + `}`
	var bodies [][]byte
	client := &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		bodies = append(bodies, body)
		reply := completeReply
		if len(bodies) == 1 {
			reply = firstReply
		} else if strings.HasSuffix(r.URL.Path, "/input_tokens") {
			reply = `{"input_tokens":42}`
		}
		return requestReply(r, http.StatusOK, reply), nil
	})}
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "test-key"), HTTPClient: client}, openai.ModelConfig{Model: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	req := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})}})
	first, err := m.Generate(context.Background(), req)
	if err != nil || first.StopReason != model.ToolCalls || first.Message.Replay().Empty() {
		t.Fatalf("seed response: %+v %v", first, err)
	}
	{
		input := req.Input()
		input.Messages = append(input.Messages, first.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "empty", Data: json.RawMessage("{\"text\":\"\"}")}), model.NewToolResult(model.ToolResultInput{CallID: "error", Data: json.RawMessage("{\"text\":\"\\u003cfailed\\u003e\\n茶\"}"), Error: &model.ToolError{Message: "tool failed"}})}}))
		req = model.NewRequest(input)
	}
	if _, err := m.CountInputTokens(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	want := requestJSON(t, []byte(native)).([]any)
	for _, body := range bodies[1:] {
		input := requestJSON(t, body).(map[string]any)["input"].([]any)
		if len(input) != 7 || !reflect.DeepEqual(input[1:5], want) {
			t.Fatal("native reasoning, phase, ordering, or numeric lexemes changed")
		}
		results := `[{"type":"function_call_output","call_id":"empty","output":"{\"call_id\":\"empty\",\"data\":{\"text\":\"\"},\"error\":null}"},{"type":"function_call_output","call_id":"error","output":"{\"call_id\":\"error\",\"data\":{\"text\":\"\\u003cfailed\\u003e\\n茶\"},\"error\":{\"message\":\"tool failed\"}}"}]`
		if !reflect.DeepEqual(input[5:], requestJSON(t, []byte(results))) {
			t.Fatalf("empty/error results changed: %+v", input[5:])
		}
	}
}

func TestOpenAITransportErrorsAndCancellation(t *testing.T) {
	for _, count := range []bool{false, true} {
		call := func(ctx context.Context, m *openai.Model) error {
			req := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})}})
			if count {
				_, err := m.CountInputTokens(ctx, req)
				return err
			}
			_, err := m.Generate(ctx, req)
			return err
		}
		t.Run(fmt.Sprintf("count=%t", count), func(t *testing.T) {
			for _, status := range []int{401, 429, 503} {
				calls := 0
				m, err := bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "key"), HTTPClient: &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					r.Body.Close()
					return requestReply(r, status, `{"error":{"message":"scripted","type":"test_error","code":"retry_later","param":"input"}}`), nil
				})}}, openai.ModelConfig{Model: "fake"})
				if err != nil {
					t.Fatal(err)
				}
				err = call(context.Background(), m)
				var apiError *provider.APIError
				if !errors.As(err, &apiError) || apiError.StatusCode != status || apiError.Message != "scripted" || calls != 1 {
					t.Fatalf("status %d: API error inspection or retry policy changed: %v, calls=%d", status, err, calls)
				}
			}
			started := make(chan struct{})
			m, err := bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "key"), HTTPClient: &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				close(started)
				<-r.Context().Done()
				return nil, r.Context().Err()
			})}}, openai.ModelConfig{Model: "fake"})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- call(ctx, m) }()
			select {
			case <-started:
				cancel()
			case <-ctx.Done():
				t.Fatal("custom transport was not called")
			}
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("request cancellation changed: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("canceled request did not return")
			}
		})
	}
}

func TestOpenAIJSONNumberSchemaRemainsNumeric(t *testing.T) {
	var received []byte
	client := &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var err error
		received, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		return requestReply(r, http.StatusOK, completeReply), nil
	})}
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "key"), HTTPClient: client}, openai.ModelConfig{Model: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Generate(context.Background(), model.NewRequest(model.RequestInput{
		Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})},
		Tools:    []model.ToolDefinition{testToolDefinition(model.ToolDefinitionInput{Name: "echo", Parameters: map[string]any{"type": "object", "default": json.Number("9007199254740993")}})},
	}))
	if err != nil {
		t.Fatal(err)
	}
	body := requestJSON(t, received).(map[string]any)
	schema := body["tools"].([]any)[0].(map[string]any)["parameters"].(map[string]any)
	if got := schema["default"]; got != json.Number("9007199254740993") {
		t.Fatalf("JSON number changed type or precision: got %T(%v), want number 9007199254740993", got, got)
	}
}

func TestOpenAIEnvironmentConnectionDefaults(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "https://environment.invalid/prefix/v1")
	t.Setenv("OPENAI_API_KEY", "environment-key")
	t.Setenv("OPENAI_ORG_ID", "organization")
	t.Setenv("OPENAI_PROJECT_ID", "project")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-Custom: frozen\nOpenAI-Project: custom-project\nAuthorization: Bearer ignored")
	for _, explicit := range []bool{false, true} {
		wantBase, wantKey := "https://environment.invalid/prefix/v1", "source-key"
		cfg := openai.ClientConfig{Connection: testConnection(t, wantKey)}
		if explicit {
			cfg.BaseURL = "https://explicit.invalid/prefix/v1"
			wantBase, wantKey = cfg.BaseURL, "explicit-key"
			cfg.Connection = testConnection(t, wantKey)
		}
		calls := 0
		cfg.HTTPClient = &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			calls++
			if r.URL.String() != wantBase+"/responses" || r.Header.Get("Authorization") != "Bearer "+wantKey || r.Header.Get("OpenAI-Organization") != "organization" || r.Header.Get("OpenAI-Project") != "custom-project" || r.Header.Get("X-Custom") != "frozen" {
				return nil, fmt.Errorf("connection configuration changed")
			}
			return requestReply(r, 200, completeReply), nil
		})}
		client, err := openai.NewClient(openai.WithEnvironment(cfg))
		if err != nil {
			t.Fatal(err)
		}
		m, err := client.SelectModel(openai.ModelConfig{Model: "fake"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{})); err != nil || calls != 1 {
			t.Fatalf("explicit=%t: %v calls=%d", explicit, err, calls)
		}
	}
}
