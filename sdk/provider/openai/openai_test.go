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
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

const completeReply = `{"id":"response","status":"completed","output":[],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`

func requestReply(r *http.Request, status int, body string) *http.Response {
	reply := providertest.JSONResponse(r, status, body)
	reply.Header.Set("X-Request-Id", "request-test")
	return reply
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

func TestRuntimeContextWireAndPromotion(t *testing.T) {
	user := model.NewMessage(model.MessageInput{Role: model.User, Text: "[Runtime context]\nunaltered user input"})
	developer := model.NewMessage(model.MessageInput{Role: model.Developer, Text: "[Runtime context]\nroute changed"})
	notice := model.NewMessage(model.MessageInput{Role: model.Developer, Text: "[System notice]\nworking"})
	for _, tc := range []struct {
		name, endpoint, modelID, role string
		promotes                      bool
	}{
		{"qualified", "", "gpt-6-luna", "developer", true},
		{"other native model", "https://api.openai.com/v1/", "gpt-5.4-mini", "developer", false},
		{"alternate endpoint", "https://example.invalid/v1", "gpt-6-luna", "user", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var inputs [][]json.RawMessage
			transport := providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				var body struct{ Input []json.RawMessage }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				inputs = append(inputs, body.Input)
				response := completeReply
				if strings.HasSuffix(r.URL.Path, "/input_tokens") {
					response = `{"input_tokens":42}`
				}
				return requestReply(r, http.StatusOK, response), nil
			})
			client, err := openai.NewClient(openai.ClientConfig{Connection: providertest.Connection(t, "test-key"), BaseURL: tc.endpoint, HTTPClient: &http.Client{Transport: transport}})
			if err != nil {
				t.Fatal(err)
			}
			clients, err := model.NewClientSet(map[string]model.Client{"provider": client})
			if err != nil {
				t.Fatal(err)
			}
			m, err := clients.SelectModel("provider", openai.ModelConfig{Model: tc.modelID})
			if err != nil {
				t.Fatal(err)
			}
			if promoted, ok := m.(model.RuntimeContextPromoter); !ok || promoted.PromotesRuntimeContext() != tc.promotes {
				t.Fatalf("wrong bound promotion capability for %s", tc.modelID)
			}
			if _, err := m.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: []model.Message{user}})); err != nil {
				t.Fatal(err)
			}
			req := model.NewRequest(model.RequestInput{Messages: []model.Message{user, developer}, RequestOnlyMessages: []model.Message{notice}})
			if _, err := m.Generate(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			if _, err := m.(model.InputTokenCounter).CountInputTokens(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			if len(inputs) != 3 || len(inputs[0]) != 1 || len(inputs[1]) != 3 || !bytes.Equal(inputs[0][0], inputs[1][0]) || !reflect.DeepEqual(inputs[1], inputs[2]) {
				t.Fatalf("prefix or count/generate inputs differ: %s", inputs)
			}
			for i, want := range []struct{ role, content string }{{"user", user.Text()}, {tc.role, developer.Text()}, {tc.role, notice.Text()}} {
				var got struct{ Role, Content string }
				if err := json.Unmarshal(inputs[1][i], &got); err != nil || got.Role != want.role || got.Content != want.content {
					t.Fatalf("message %d: %s, %v", i, inputs[1][i], err)
				}
			}
		})
	}
}

func TestOpenAIEmptyRequestWireShapes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request model.Request
		extra   string
	}{
		{"no messages or tools", model.NewRequest(model.RequestInput{}), `{}`},
		{"nil schema", model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User})}, Tools: []model.ToolDefinition{providertest.ToolDefinition(model.ToolDefinitionInput{Name: "echo"})}}), `{"input":[{"content":"","role":"user"}],"tools":[{"strict":false,"name":"echo","description":"","type":"function"}]}`},
		{"empty schema", model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User})}, Tools: []model.ToolDefinition{providertest.ToolDefinition(model.ToolDefinitionInput{Name: "echo", Parameters: map[string]any{}})}}), `{"input":[{"content":"","role":"user"}],"tools":[{"strict":false,"parameters":{},"name":"echo","description":"","type":"function"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, count := range []bool{false, true} {
				var received []byte
				client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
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
				m, err := bindOpenAIModel(openai.ClientConfig{Connection: providertest.Connection(t, "test-key"), BaseURL: "https://example.invalid/api/v1", HTTPClient: client}, openai.ModelConfig{Model: "fake"})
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
	client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var err error
		received, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		return requestReply(r, http.StatusOK, `{"input_tokens":42}`), nil
	})}
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: providertest.Connection(t, "test-key"), HTTPClient: client}, openai.ModelConfig{Model: "fake", Options: options, ReasoningEffort: "high"})
	if err != nil {
		t.Fatal(err)
	}
	options.Reasoning.Summary = "changed"
	*options.ParallelToolCalls = true
	options.Text.Verbosity = "high"
	options.ToolChoice.Name = "changed"
	options.ExtraBody["reasoning"][0] = '['
	count, err := m.CountInputTokens(context.Background(), model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})}, Tools: []model.ToolDefinition{providertest.ToolDefinition(model.ToolDefinitionInput{Name: "echo", Parameters: map[string]any{"type": "object", "default": int64(9007199254740993)}})}}))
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
	client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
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
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: providertest.Connection(t, "test-key"), HTTPClient: client}, openai.ModelConfig{Model: "fake"})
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
				m, err := bindOpenAIModel(openai.ClientConfig{Connection: providertest.Connection(t, "key"), HTTPClient: &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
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
			m, err := bindOpenAIModel(openai.ClientConfig{Connection: providertest.Connection(t, "key"), HTTPClient: &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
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
	client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var err error
		received, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		return requestReply(r, http.StatusOK, completeReply), nil
	})}
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: providertest.Connection(t, "key"), HTTPClient: client}, openai.ModelConfig{Model: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Generate(context.Background(), model.NewRequest(model.RequestInput{
		Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})},
		Tools:    []model.ToolDefinition{providertest.ToolDefinition(model.ToolDefinitionInput{Name: "echo", Parameters: map[string]any{"type": "object", "default": json.Number("9007199254740993")}})},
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
		cfg := openai.ClientConfig{Connection: providertest.Connection(t, wantKey)}
		if explicit {
			cfg.BaseURL = "https://explicit.invalid/prefix/v1"
			wantBase, wantKey = cfg.BaseURL, "explicit-key"
			cfg.Connection = providertest.Connection(t, wantKey)
		}
		calls := 0
		cfg.HTTPClient = &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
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

func bindOpenAIModel(connection openai.ClientConfig, config openai.ModelConfig) (*openai.Model, error) {
	client, err := openai.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*openai.Model), nil
}

func newResponseModel(t testing.TB, client *http.Client) *openai.Model {
	t.Helper()
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: providertest.Connection(t, "test-key"), BaseURL: "https://response.invalid/v1", HTTPClient: client}, openai.ModelConfig{Model: "configured"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func readResponseRequest(r *http.Request) ([]byte, error) {
	defer r.Body.Close()
	if r.Method != http.MethodPost || r.URL.Host != "response.invalid" || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer test-key" {
		return nil, fmt.Errorf("unexpected request: %s %s", r.Method, r.URL)
	}
	return io.ReadAll(r.Body)
}

func responseRequest() model.Request {
	return model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "inspect"})}})
}

func TestOpenAIResponseDiagnosticFields(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		want         model.Metadata
	}{
		{"present", `"id":"reported-id","model":"reported-model","service_tier":"future-tier","reasoning":{"context":"all_turns"},"prompt_cache_diagnostics":{"future":9007199254740993}`, model.Metadata{ResponseID: "reported-id", Model: "reported-model", ServiceTier: "future-tier", ReasoningContext: "all_turns", StopReason: "completed", PromptCacheDiagnostics: json.RawMessage(`{"future":9007199254740993}`)}},
		{"missing", `"unused":true`, model.Metadata{StopReason: "completed"}},
		{"null", `"id":null,"model":null,"service_tier":null,"reasoning":null,"prompt_cache_diagnostics":null`, model.Metadata{StopReason: "completed", PromptCacheDiagnostics: json.RawMessage(`null`)}},
		{"coercible values stay absent", `"id":123,"model":true,"service_tier":42,"reasoning":{"context":false}`, model.Metadata{StopReason: "completed"}},
		{"unknown diagnostic shape", `"prompt_cache_diagnostics":false`, model.Metadata{StopReason: "completed", PromptCacheDiagnostics: json.RawMessage(`false`)}},
		// Anthropic Messages fields are not part of the Responses API.
		{"anthropic fields ignored", `"stop_reason":"end_turn","input_transformations":[{"type":"kept"}]`, model.Metadata{StopReason: "completed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			m := newResponseModel(t, &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				calls++
				if _, err := readResponseRequest(r); err != nil {
					return nil, err
				}
				return requestReply(r, 200, `{"status":"completed","output":[],`+tc.fields+`}`), nil
			})})
			out, err := m.Generate(context.Background(), responseRequest())
			if err != nil || out.StopReason != model.Complete || calls != 1 {
				t.Fatalf("generate: %+v %v, calls=%d", out, err, calls)
			}
			if !reflect.DeepEqual(out.Metadata, tc.want) {
				t.Fatalf("metadata: got %+v; want %+v", out.Metadata, tc.want)
			}
		})
	}
}

func TestOpenAIResponseCounterPresenceAndSyntax(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		known       bool
		detail      bool
		want        int64
	}{
		{"missing", "", false, false, 0},
		{"null", "null", false, false, 0},
		{"zero", "0", true, true, 0},
		{"positive", "7", true, true, 7},
		{"maximum int64", "9223372036854775807", true, true, 9223372036854775807},
		{"negative input unknown; details retained", "-3", false, true, -3},
		{"numeric string", `"7"`, false, false, 0},
		{"boolean", "true", false, false, 0},
		{"exponent", "1e3", false, false, 0},
		{"decimal", "1.0", false, false, 0},
		{"overflow", "9223372036854775808", false, false, 0},
		{"object", `{}`, false, false, 0},
		{"array", `[]`, false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, cached, reasoning := "", "", ""
			if tc.value != "" {
				input = `"input_tokens":` + tc.value + `,`
				cached = `"cached_tokens":` + tc.value + `,"cache_write_tokens":` + tc.value
				reasoning = `"reasoning_tokens":` + tc.value
			}
			reply := `{"status":"completed","output":[],"model":"reported","usage":{` + input + `"output_tokens":9,"total_tokens":10,"input_tokens_details":{` + cached + `},"output_tokens_details":{` + reasoning + `}}}`
			m := newResponseModel(t, &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				if _, err := readResponseRequest(r); err != nil {
					return nil, err
				}
				return requestReply(r, 200, reply), nil
			})})
			out, err := m.Generate(context.Background(), responseRequest())
			if err != nil {
				t.Fatal(err)
			}
			if (out.InputTokenCount != nil) != tc.known {
				t.Fatalf("input count presence: %+v", out.InputTokenCount)
			}
			if tc.known {
				want := model.TokenCount{Known: true, Tokens: tc.want, Provider: "openai", Model: "configured", Source: "reported_usage", Accuracy: "reported"}
				if *out.InputTokenCount != want {
					t.Fatalf("input count: %+v; want %+v", out.InputTokenCount, want)
				}
			}
			for name, got := range map[string]*int64{"cached": out.Usage.CachedInputTokens, "writes": out.Usage.CacheWriteTokens, "reasoning": out.Usage.ReasoningTokens} {
				if (got != nil) != tc.detail || got != nil && *got != tc.want {
					t.Fatalf("%s detail: %v; expected presence=%t value=%d", name, got, tc.detail, tc.want)
				}
			}
			if out.Usage.OutputTokens != 9 || out.Usage.TotalTokens != 10 || out.Metadata.Model != "reported" {
				t.Fatalf("reported totals, subset accounting, or model changed: %+v", out)
			}
		})
	}
}

func TestOpenAICacheCountersAreSubsetsOfInput(t *testing.T) {
	m := newResponseModel(t, &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		if _, err := readResponseRequest(r); err != nil {
			return nil, err
		}
		return requestReply(r, 200, `{"status":"completed","output":[],"usage":{"input_tokens":12000,"output_tokens":20,"total_tokens":12020,"input_tokens_details":{"cached_tokens":4000,"cache_write_tokens":7000}}}`), nil
	})})
	out, err := m.Generate(t.Context(), responseRequest())
	if err != nil {
		t.Fatal(err)
	}
	if out.Usage.InputTokens != 12000 || out.Usage.TotalTokens != 12020 || out.InputTokenCount == nil || out.InputTokenCount.Tokens != 12000 {
		t.Fatalf("cache subsets changed input totals: %+v", out)
	}
	if out.Usage.CachedInputTokens == nil || *out.Usage.CachedInputTokens != 4000 || out.Usage.CacheWriteTokens == nil || *out.Usage.CacheWriteTokens != 7000 {
		t.Fatalf("cache subsets missing: %+v", out.Usage)
	}
}

func TestOpenAIResponseDiagnosticsOwnTheirJSON(t *testing.T) {
	native := `[{"type":"reasoning","id":"reasoning","summary":[],"encrypted_content":"private-signature","future":{"number":9007199254740993}},{"type":"message","id":"message","role":"assistant","status":"completed","phase":"final_answer","content":[{"type":"output_text","text":"done","annotations":[]}]}]`
	reply := `{"status":"completed","output":` + native + `,"prompt_cache_diagnostics":{"cache":"kept"}}`
	var sent [][]byte
	m := newResponseModel(t, &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		body, err := readResponseRequest(r)
		if err != nil {
			return nil, err
		}
		sent = append(sent, body)
		return requestReply(r, 200, reply), nil
	})})
	first, err := m.Generate(context.Background(), responseRequest())
	if err != nil {
		t.Fatal(err)
	}
	first.Metadata.PromptCacheDiagnostics[0] = '['
	req := responseRequest()
	{
		input := req.Input()
		input.Messages = append(input.Messages, first.Message, model.NewMessage(model.MessageInput{Role: model.User, Text: "continue"}))
		req = model.NewRequest(input)
	}
	second, err := m.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if string(second.Metadata.PromptCacheDiagnostics) != `{"cache":"kept"}` {
		t.Fatal("mutating returned diagnostics changed another response")
	}
	input := requestJSON(t, sent[1]).(map[string]any)["input"].([]any)
	if !reflect.DeepEqual(input[1:3], requestJSON(t, []byte(native))) {
		t.Fatal("mutating diagnostics changed native replay")
	}
	metadata, err := json.Marshal(second.Metadata)
	if err != nil || bytes.Contains(metadata, []byte("private-signature")) {
		t.Fatal("opaque reasoning leaked into diagnostics")
	}
}

func TestOpenAIRejectsNonAssistantOutputMessages(t *testing.T) {
	for _, tc := range []struct {
		name, role string
		valid      bool
	}{
		{"assistant", `"role":"assistant",`, true},
		{"missing", "", false},
		{"null", `"role":null,`, false},
		{"user", `"role":"user",`, false},
		{"system", `"role":"system",`, false},
		{"developer", `"role":"developer",`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			m := newResponseModel(t, &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				calls++
				if _, err := readResponseRequest(r); err != nil {
					return nil, err
				}
				body := fmt.Sprintf(`{"id":"role-response","status":"completed","output":[{"type":"message",%s"content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":13,"output_tokens":2,"total_tokens":15}}`, tc.role)
				return requestReply(r, http.StatusOK, body), nil
			})})
			out, err := m.Generate(t.Context(), responseRequest())
			if (err == nil) != tc.valid {
				t.Fatalf("unexpected role outcome: %v", err)
			}
			if calls != 1 || out.Message.Replay().Empty() || out.Metadata.ResponseID != "role-response" || out.Usage.InputTokens != 13 || out.Usage.OutputTokens != 2 || out.Usage.TotalTokens != 15 || out.InputTokenCount == nil || out.InputTokenCount.Tokens != 13 {
				t.Fatalf("response diagnostics lost or request retried: %+v calls=%d", out, calls)
			}
			if tc.valid && (out.StopReason != model.Complete || out.Message.Text() != "answer") {
				t.Fatalf("valid assistant output rejected: %+v", out)
			}
		})
	}
}

// BenchmarkOpenAIRequests includes the real adapter and deterministic transport,
// excluding model inference and socket scheduling from the encoder comparison.
func BenchmarkOpenAIRequests(b *testing.B) {
	for _, largeReasoning := range []bool{false, true} {
		b.Run(fmt.Sprintf("reasoning_options=%t", largeReasoning), func(b *testing.B) {
			const rounds = 50
			ctx := context.Background()
			seeding, seed := true, 0
			options := openai.Options{}
			effort := ""
			cipher := ""
			if largeReasoning {
				effort = "high"
				cipher = strings.Repeat("a", 128*1024)
				options.Reasoning = &openai.ReasoningOptions{Summary: "auto"}
				options.Text = &openai.TextOptions{Verbosity: "low"}
				options.ExtraBody = map[string]json.RawMessage{"reasoning": json.RawMessage(`{"future":true}`)}
			}
			client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				if r.URL.Host != "benchmark.invalid" || r.URL.Path != "/v1/responses" || r.Method != http.MethodPost {
					return nil, fmt.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return nil, err
				}
				reply := completeReply
				if seeding {
					reasoning := ""
					if seed == 0 && largeReasoning {
						reasoning = fmt.Sprintf(`{"type":"reasoning","id":"reasoning","summary":[],"encrypted_content":%q},`, cipher)
					}
					reply = fmt.Sprintf(`{"id":"seed","status":"completed","output":[%s{"type":"function_call","call_id":"call-%d","name":"echo","arguments":"{}","status":"completed"}]}`, reasoning, seed)
					seed++
				}
				return requestReply(r, http.StatusOK, reply), nil
			})}
			m, err := bindOpenAIModel(openai.ClientConfig{Connection: providertest.Connection(b, "fake"), BaseURL: "https://benchmark.invalid/v1", HTTPClient: client}, openai.ModelConfig{Model: "fake", Options: options, ReasoningEffort: effort})
			if err != nil {
				b.Fatal(err)
			}
			req := model.RequestInput{SystemPrompt: "Benchmark complete supported OpenAI input.", Tools: []model.ToolDefinition{providertest.ToolDefinition(model.ToolDefinitionInput{Name: "echo", Description: "Echo.", Parameters: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}})}}
			for i := range rounds {
				user := model.NewMessage(model.MessageInput{Role: model.User, Text: strings.Repeat("x", 256)})
				out, err := m.Generate(ctx, model.NewRequest(model.RequestInput{Messages: []model.Message{user}}))
				if err != nil || out.StopReason != model.ToolCalls || out.Message.ToolCalls().Len() != 1 {
					b.Fatalf("seed %d: %+v %v", i, out, err)
				}
				req.Messages = append(req.Messages, user, out.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: fmt.Sprintf("call-%d", i), Name: "echo", Data: providertest.TextData(strings.Repeat("y",
					4096)),
				})}}))
			}
			req.Messages = append(req.Messages, model.NewMessage(model.MessageInput{Role: model.User, Text: "finish"}))
			seeding = false
			frozen := model.NewRequest(req)
			b.ReportAllocs()
			for b.Loop() {
				out, err := m.Generate(ctx, frozen)
				if err != nil || out.StopReason != model.Complete {
					b.Fatalf("generate: %+v %v", out, err)
				}
			}
		})
	}
}

// BenchmarkOpenAIContext4MiB measures one generation with a fixed large input.
// The deterministic transport drains requests without decoding them while timed.
func BenchmarkOpenAIContext4MiB(b *testing.B) {
	text := strings.Repeat("x", 4<<20)
	validate := true
	m := newResponseModel(b, &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
			return nil, fmt.Errorf("unexpected endpoint")
		}
		if validate {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			if err := validateSingleUserRequest(body, text); err != nil {
				return nil, err
			}
		} else if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return nil, err
		}
		return requestReply(r, http.StatusOK, completeReply), nil
	})})
	req := model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: text})}}
	if _, err := m.Generate(context.Background(), model.NewRequest(req)); err != nil {
		b.Fatal(err)
	}
	validate = false
	frozen := model.NewRequest(req)
	b.ReportAllocs()
	for b.Loop() {
		out, err := m.Generate(context.Background(), frozen)
		if err != nil || out.StopReason != model.Complete {
			b.Fatalf("generate: %+v %v", out, err)
		}
	}
}

func validateSingleUserRequest(body []byte, text string) error {
	var request struct {
		Model string
		Input []struct{ Role, Content string }
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return err
	}
	if request.Model != "configured" || len(request.Input) != 1 || request.Input[0].Role != "user" || request.Input[0].Content != text {
		return fmt.Errorf("unexpected model or input")
	}
	return nil
}

// BenchmarkOpenAIResponses measures incoming HTTP response decoding, native
// replay ownership, and diagnostics for one request; history does not grow.
func BenchmarkOpenAIResponses(b *testing.B) {
	for _, size := range []int{0, 128 << 10, 1 << 20} {
		b.Run(fmt.Sprintf("reasoning_bytes=%d", size), func(b *testing.B) {
			reply := fmt.Sprintf(`{"id":"response","model":"reported","status":"completed","output":[{"type":"reasoning","id":"reasoning","summary":[],"encrypted_content":%q},{"type":"message","id":"message","role":"assistant","phase":"final_answer","status":"completed","content":[{"type":"output_text","text":"done","annotations":[]}]}],"reasoning":{"context":"all_turns"},"prompt_cache_diagnostics":{"mode":"benchmark"},"usage":{"input_tokens":17,"output_tokens":3,"total_tokens":20,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":2}}}`, strings.Repeat("a", size))
			calls := 0
			m := newResponseModel(b, &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				body, err := readResponseRequest(r)
				if err != nil {
					return nil, err
				}
				if err := validateSingleUserRequest(body, "inspect"); err != nil {
					return nil, err
				}
				calls++
				return requestReply(r, 200, reply), nil
			})})
			req := responseRequest()
			ctx := context.Background()
			b.SetBytes(int64(len(reply)))
			b.ReportAllocs()
			for b.Loop() {
				out, err := m.Generate(ctx, req)
				if err != nil || out.StopReason != model.Complete || out.Message.Text() != "done" || out.InputTokenCount == nil || out.InputTokenCount.Tokens != 17 || out.Metadata.ResponseID != "response" {
					b.Fatalf("generate: %+v %v", out, err)
				}
			}
			if calls != b.N {
				b.Fatalf("unexpected request count: %d, want %d", calls, b.N)
			}
		})
	}
}

// BenchmarkOpenAIRequestEscaping records serialized request size as well as
// allocation cost so a faster encoding cannot hide wire expansion.
func BenchmarkOpenAIRequestEscaping(b *testing.B) {
	for _, tc := range []struct{ name, text string }{
		{"ascii", strings.Repeat("plain code and documentation. ", 1024)},
		{"html_code", strings.Repeat("<div data-x=\"a&b\">const x = a < b && b > c; 中文\\path\n</div>\n", 512)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var wireBytes int64
			calls := 0
			m := newResponseModel(b, &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				body, err := readResponseRequest(r)
				if err != nil {
					return nil, err
				}
				if err := validateSingleUserRequest(body, tc.text); err != nil {
					return nil, err
				}
				wireBytes += int64(len(body))
				calls++
				return requestReply(r, 200, completeReply), nil
			})})
			req := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: tc.text})}})
			ctx := context.Background()
			b.ReportAllocs()
			for b.Loop() {
				out, err := m.Generate(ctx, req)
				if err != nil || out.StopReason != model.Complete {
					b.Fatalf("generate: %+v %v", out, err)
				}
			}
			if calls != b.N {
				b.Fatalf("unexpected request count: %d, want %d", calls, b.N)
			}
			b.ReportMetric(float64(wireBytes)/float64(b.N), "request-B/op")
		})
	}
}

func storageRequest(name string) (model.Request, string) {
	var input model.RequestInput
	var source string
	switch name {
	case "plain16MiB":
		source = strings.Repeat("x", 16<<20)
	case "escaped4MiB":
		source = strings.Repeat("source\n\t\"code\\中文", (4<<20)/len("source\n\t\"code\\中文"))
	case "tools50", "tools500":
		count := 50
		if name == "tools500" {
			count = 500
		}
		for i := range count {
			id := fmt.Sprint(i)
			input.Messages = append(input.Messages, model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: id, Name: "echo", Arguments: json.RawMessage(`{}`)})}}), model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: id, Name: "echo", Data: providertest.TextData(strings.Repeat("source\n", 585))})}}))
		}
		source = "finish"
	default:
		panic("unknown storage workload")
	}
	input.Messages = append(input.Messages, model.NewMessage(model.MessageInput{Role: model.User, Text: source}))
	return model.NewRequest(input), source
}

var storageAdmissionSink model.Message

func BenchmarkSharedStorageAdmission(b *testing.B) {
	for _, name := range []string{"plain16MiB", "escaped4MiB"} {
		b.Run(name, func(b *testing.B) {
			source := strings.Repeat("x", 16<<20)
			if name == "escaped4MiB" {
				const unit = "source\n\t\"code\\中文"
				source = strings.Repeat(unit, (4<<20)/len(unit))
			}
			input := model.MessageInput{Role: model.User, Text: source}
			if got := model.NewMessage(input).Text(); got != source {
				b.Fatal("message text changed")
			}
			defer func() { storageAdmissionSink = model.Message{} }()
			b.ReportAllocs()
			for b.Loop() {
				storageAdmissionSink = model.NewMessage(input)
			}
		})
	}
}

func BenchmarkSharedStorageGenerate(b *testing.B) {
	for _, name := range []string{"plain16MiB", "escaped4MiB", "tools50", "tools500"} {
		b.Run(name, func(b *testing.B) {
			validate := true
			req, source := storageRequest(name)
			m := newResponseModel(b, &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				if validate {
					raw, err := io.ReadAll(r.Body)
					if err != nil {
						return nil, err
					}
					if int64(len(raw)) != r.ContentLength {
						return nil, fmt.Errorf("length mismatch")
					}
					var wire struct {
						Input []struct {
							Content string `json:"content"`
							Output  string `json:"output"`
						}
					}
					if err = json.Unmarshal(raw, &wire); err != nil {
						return nil, err
					}
					if len(wire.Input) == 0 || wire.Input[len(wire.Input)-1].Content != source {
						return nil, fmt.Errorf("wrong history")
					}
					if strings.HasPrefix(name, "tools") {
						var envelope struct {
							Data struct {
								Text string `json:"text"`
							}
						}
						if err = json.Unmarshal([]byte(wire.Input[1].Output), &envelope); err != nil || envelope.Data.Text != strings.Repeat("source\n", 585) {
							return nil, fmt.Errorf("wrong tool envelope: %v", err)
						}
					}
				} else if _, err := io.Copy(io.Discard, struct{ io.Reader }{r.Body}); err != nil {
					return nil, err
				}
				return requestReply(r, 200, completeReply), nil
			})})
			if _, err := m.Generate(b.Context(), req); err != nil {
				b.Fatal(err)
			}
			validate = false
			source = ""
			b.ReportAllocs()
			for b.Loop() {
				if _, err := m.Generate(b.Context(), req); err != nil {
					b.Fatal(err)
				}
			}
			runtime.KeepAlive(req)
		})
	}
}

func storageHeap() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// BenchmarkSharedStorageLiveMemory pauses the real adapter after HTTP body
// construction and reports two-GC live heap checkpoints above the baseline.
// Run one case per process with -benchtime 1x; these are not peak RSS.
func BenchmarkSharedStorageLiveMemory(b *testing.B) {
	for _, name := range []string{"plain16MiB", "escaped4MiB", "tools50", "tools500"} {
		for _, retainSource := range []bool{false, true} {
			b.Run(fmt.Sprintf("%s/retainSource=%t", name, retainSource), func(b *testing.B) {
				var history, held int64
				for b.Loop() {
					history, held = liveStorageHeap(b, name, retainSource)
				}
				b.ReportMetric(float64(history), "history-B")
				b.ReportMetric(float64(held), "held-B")
				b.ReportMetric(float64(held-history), "request-B")
			})
		}
	}
}

// liveStorageHeap returns the heap held by the request history and by the
// in-flight request, each above the baseline taken before the workload exists.
func liveStorageHeap(b *testing.B, name string, retainSource bool) (history, held int64) {
	ctx, cancel := context.WithTimeout(b.Context(), 15*time.Second)
	defer cancel()
	ready, release := make(chan struct{}), make(chan struct{})
	m := newResponseModel(b, &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		close(ready)
		select {
		case <-release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		if _, err := io.Copy(io.Discard, struct{ io.Reader }{r.Body}); err != nil {
			return nil, err
		}
		return requestReply(r, 200, completeReply), nil
	})})
	base := storageHeap()
	req, source := storageRequest(name)
	if !retainSource {
		source = ""
	}
	historyHeap := storageHeap()
	done := make(chan error, 1)
	go func() { _, err := m.Generate(ctx, req); done <- err }()
	joined := false
	defer func() {
		cancel()
		if joined {
			return
		}
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			b.Error("generation did not stop")
		}
	}()
	select {
	case <-ready:
	case err := <-done:
		joined = true
		b.Fatalf("generation failed before request: %v", err)
	case <-ctx.Done():
		b.Fatal(ctx.Err())
	}
	heldHeap := storageHeap()
	close(release)
	select {
	case err := <-done:
		joined = true
		if err != nil {
			b.Fatal(err)
		}
	case <-ctx.Done():
		b.Fatal(ctx.Err())
	}
	runtime.KeepAlive(req)
	runtime.KeepAlive(source)
	runtime.KeepAlive(m)
	return int64(historyHeap) - int64(base), int64(heldHeap) - int64(base)
}

func TestPrewarmingCannotDisableGeneration(t *testing.T) {
	_, err := bindOpenAIModel(openai.ClientConfig{Connection: providertest.Connection(t, "test")},
		openai.ModelConfig{Model: "fake", Options: openai.Options{ExtraBody: map[string]json.RawMessage{"prompt_cache_options": json.RawMessage(`{"prewarm":true}`)}}})
	if err == nil {
		t.Fatal("prewarm disables generation and must be rejected")
	}
}

type foreignOpenAIConfig struct{}

func (foreignOpenAIConfig) ProviderID() string { return "openai" }

func TestAdapterRejectsWrongConcreteConfiguration(t *testing.T) {
	client, _ := openai.NewClient(openai.ClientConfig{Connection: provider.EnvironmentConnection()})
	clients, _ := model.NewClientSet(map[string]model.Client{"company": client})
	if _, err := clients.SelectModel("company", foreignOpenAIConfig{}); err == nil {
		t.Fatal("wrong concrete config accepted")
	}
}
