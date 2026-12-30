package openrouter_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/provider/openrouter"
)

func TestToolReplayAndFrozenOptions(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "router-key")
	t.Setenv("OPENAI_API_KEY", "wrong-key")
	native := `{"role":"assistant", "content":null,"reasoning":"Thinking","reasoning_details":[{"type":"reasoning.encrypted","data":"opaque","unknown":9007199254740993}],"tool_calls":[{"id":"call","type":"function","function":{"name":"echo","arguments":"{}"}}],"future":true}`
	var requests [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer router-key" {
			t.Errorf("bad request: %s %s %s", r.Method, r.URL, r.Header.Get("Authorization"))
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		requests = append(requests, body)
		if len(requests) == 1 {
			fmt.Fprintf(w, `{"id":"reply","model":"resolved-model","choices":[{"index":0,"message":%s,"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":8,"total_tokens":20,"completion_tokens_details":{"reasoning_tokens":0},"prompt_tokens_details":{"cached_tokens":5}}}`, native)
		} else {
			io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"Done","reasoning":"Summary","reasoning_details":[{"type":"reasoning.text","text":"Summary"}]},"finish_reason":"stop"}]}`)
		}
	}))
	defer server.Close()
	client, err := openrouter.NewClient(openrouter.ClientConfig{Connection: provider.EnvironmentConnection(), BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	routing := &openrouter.ProviderOptions{Only: []string{"chosen"}, AllowFallbacks: new(false), RequireParameters: new(true), Sort: "latency"}
	cfg := openrouter.ModelConfig{Model: "configured-model", ReasoningEffort: "high", Options: openrouter.Options{Provider: routing, ParallelToolCalls: new(false)}}
	m, err := client.SelectModel(cfg)
	if err != nil {
		t.Fatal(err)
	}
	routing.Only[0] = "mutated"
	*routing.AllowFallbacks = true
	user := model.NewMessage(model.MessageInput{Role: model.User, Text: "Hello"})
	first, err := m.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: []model.Message{user}}))
	if err != nil {
		t.Fatal(err)
	}
	if first.StopReason != model.ToolCalls || first.Message.Reasoning().At(0) != "Thinking" || first.Message.Text() != "" {
		t.Fatalf("bad response: %+v", first)
	}
	if first.Message.Replay().Blocks().At(0).String() != native {
		t.Fatal("native message changed")
	}
	if first.Usage.TotalTokens != 20 || first.Usage.ReasoningTokens == nil || *first.Usage.ReasoningTokens != 0 || first.Usage.CachedInputTokens == nil || *first.Usage.CachedInputTokens != 5 {
		t.Fatalf("bad usage: %+v", first.Usage)
	}
	tool := model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "echo", Data: json.RawMessage(`{}`)})}})
	developer := model.NewMessage(model.MessageInput{Role: model.Developer, Text: "[Runtime context]\nroute changed"})
	second, err := m.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: []model.Message{user, first.Message, tool, developer}}))
	if err != nil {
		t.Fatal(err)
	}
	if second.Message.Text() != "Done" || second.Message.Reasoning().Len() != 1 || second.Message.Reasoning().At(0) != "Summary" || second.Usage.ReasoningTokens != nil {
		t.Fatalf("bad response: %+v", second)
	}
	var wire struct {
		Provider struct {
			Only           []string `json:"only"`
			AllowFallbacks *bool    `json:"allow_fallbacks"`
		}
		Reasoning struct{ Effort string }
		Parallel  *bool `json:"parallel_tool_calls"`
		Messages  []json.RawMessage
	}
	if err := json.Unmarshal(requests[1], &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Provider.Only[0] != "chosen" || wire.Provider.AllowFallbacks == nil || *wire.Provider.AllowFallbacks || wire.Reasoning.Effort != "high" || wire.Parallel == nil || *wire.Parallel {
		t.Fatalf("bad frozen options: %s", requests[1])
	}
	if string(wire.Messages[1]) != native {
		t.Fatalf("native replay changed: %s", wire.Messages[1])
	}
	var contextMessage struct{ Role, Content string }
	if err := json.Unmarshal(wire.Messages[3], &contextMessage); err != nil || contextMessage.Role != "user" || contextMessage.Content != developer.Text() {
		t.Fatalf("portable runtime context changed: %s, %v", wire.Messages[3], err)
	}
	other, err := client.SelectModel(openrouter.ModelConfig{Model: "other"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = other.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: []model.Message{user, first.Message, tool}}))
	if !errors.Is(err, openrouter.ErrIncompatibleReplay) {
		t.Fatalf("model mismatch: got %v, want %v", err, openrouter.ErrIncompatibleReplay)
	}
	endpointClient, err := openrouter.NewClient(openrouter.ClientConfig{Connection: provider.EnvironmentConnection(), BaseURL: server.URL + "/different"})
	if err != nil {
		t.Fatal(err)
	}
	endpointModel, err := endpointClient.SelectModel(openrouter.ModelConfig{Model: "configured-model"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = endpointModel.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: []model.Message{user, first.Message, tool}}))
	if !errors.Is(err, openrouter.ErrIncompatibleReplay) {
		t.Fatalf("endpoint mismatch: got %v, want %v", err, openrouter.ErrIncompatibleReplay)
	}
	reset, err := other.(model.ContextResetter).ResetContext(t.Context(), []model.Message{user, first.Message, tool})
	if err != nil {
		t.Fatal(err)
	}
	if reset[1].Replay().Blocks().Len() != 0 {
		t.Fatal("explicit reset kept replay")
	}
	if _, err := other.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: reset})); err != nil {
		t.Fatalf("reset history not portable: %v", err)
	}
	if len(requests) != 3 {
		t.Fatalf("unexpected request count %d", len(requests))
	}

}

func TestSelectionValidationAndNoIO(t *testing.T) {
	calls := 0
	client, err := openrouter.NewClient(openrouter.ClientConfig{Connection: provider.ConnectionConfig{Authenticate: func(context.Context, *http.Request) error {
		calls++
		return errors.New("unexpected authentication")
	}}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := client.SelectModel(openrouter.ModelConfig{Model: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("selection resolved credentials")
	}
	cases := []model.Config{
		nil, openai.ModelConfig{Model: "test"}, openrouter.ModelConfig{}, openrouter.ModelConfig{Model: "test", InputContextWindowTokens: -1},
		openrouter.ModelConfig{Model: "test", Options: openrouter.Options{Provider: &openrouter.ProviderOptions{Sort: "bad"}}},
		openrouter.ModelConfig{Model: "test", Options: openrouter.Options{Provider: &openrouter.ProviderOptions{DataCollection: "bad"}}},
		openrouter.ModelConfig{Model: "test", ReasoningEffort: "high", Options: openrouter.Options{Reasoning: &openrouter.ReasoningOptions{MaxTokens: new(100)}}},
		openrouter.ModelConfig{Model: "test", ReasoningEffort: "high", Options: openrouter.Options{ExtraBody: map[string]json.RawMessage{"reasoning": json.RawMessage(`{"max_tokens":100}`)}}},
		openrouter.ModelConfig{Model: "test", Options: openrouter.Options{ExtraBody: map[string]json.RawMessage{"messages": json.RawMessage(`[]`)}}},
		openrouter.ModelConfig{Model: "test", Options: openrouter.Options{Provider: &openrouter.ProviderOptions{Sort: "latency"}, ExtraBody: map[string]json.RawMessage{"provider": json.RawMessage(`{"sort":"latency"}`)}}},
	}
	for i, cfg := range cases {
		if _, err := client.SelectModel(cfg); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.Generate(ctx, model.NewRequest(model.RequestInput{})); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
}

func TestMalformedRepliesAndEmbeddedErrors(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "key")
	for _, body := range []string{`{"error":{"code":429,"message":"limited"}}`, `{"choices":[{"index":0,"error":{"code":"unavailable","message":"failed"}}]}`, `{}`, `{"choices":[{"index":0,"message":{"role":"assistant","content":[]},"finish_reason":"stop"}]}`, `{"choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"type":"hosted"}]},"finish_reason":"tool_calls"}]}`} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
			defer server.Close()
			c, err := openrouter.NewClient(openrouter.ClientConfig{Connection: provider.EnvironmentConnection(), BaseURL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			m, err := c.SelectModel(openrouter.ModelConfig{Model: "test"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = m.Generate(t.Context(), model.NewRequest(model.RequestInput{}))
			if err == nil {
				t.Fatal("malformed/error reply accepted")
			}
			if strings.Contains(body, `"error"`) {
				var api *provider.APIError
				if !errors.As(err, &api) || api.Provider != "openrouter" || (api.Code != "429" && api.Code != "unavailable") {
					t.Fatalf("lost API error: %v", err)
				}
			}
		})
	}
}

func TestUnsupportedGeneratedOutputRetainsReplay(t *testing.T) {
	for _, field := range []string{`"images":[{"image_url":{"url":"data:image/png;base64,AAAA"}}]`, `"audio":{"id":"audio"}`, `"function_call":{"name":"legacy","arguments":"{}"}`} {
		t.Run(field, func(t *testing.T) {
			t.Setenv("OPENROUTER_API_KEY", "key")
			native := `{"role":"assistant","content":null,` + field + `}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"choices":[{"index":0,"message":%s,"finish_reason":"stop"}]}`, native)
			}))
			defer server.Close()
			client, err := openrouter.NewClient(openrouter.ClientConfig{Connection: provider.EnvironmentConnection(), BaseURL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			m, err := client.SelectModel(openrouter.ModelConfig{Model: "test"})
			if err != nil {
				t.Fatal(err)
			}
			out, err := m.Generate(t.Context(), model.NewRequest(model.RequestInput{}))
			if err == nil {
				t.Fatal("unsupported output accepted")
			}
			if out.Message.Replay().Blocks().At(0).String() != native {
				t.Fatal("lost unsupported native output")
			}
		})
	}
}

func TestDefaultEndpointAndHTTPError(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "key")
	t.Setenv("OPENAI_BASE_URL", "https://wrong.invalid/v1")
	httpClient := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://openrouter.ai/api/v1/chat/completions" {
			t.Errorf("wrong default endpoint: %s", r.URL)
		}
		var wire map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
			t.Error(err)
		}
		if _, ok := wire["provider"]; ok {
			t.Error("absent provider preferences serialized")
		}
		return &http.Response{StatusCode: 401, Header: http.Header{"X-Request-Id": []string{"req"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"unauthorized","code":"auth"}}`)), Request: r}, nil
	})}
	client, err := openrouter.NewClient(openrouter.ClientConfig{Connection: provider.EnvironmentConnection(), HTTPClient: httpClient})
	if err != nil {
		t.Fatal(err)
	}
	m, err := client.SelectModel(openrouter.ModelConfig{Model: "test"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Generate(t.Context(), model.NewRequest(model.RequestInput{}))
	var api *provider.APIError
	if !errors.As(err, &api) || api.StatusCode != 401 || api.Provider != "openrouter" || api.RequestID != "req" {
		t.Fatalf("bad error: %v", err)
	}
}

func TestToolsAndStructuredOutputWire(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tools []struct {
				Type     string
				Function struct {
					Name       string
					Strict     bool
					Parameters struct {
						Type                 string
						AdditionalProperties *bool `json:"additionalProperties"`
					}
				}
			}
			Format struct {
				Type   string
				Schema struct {
					Name   string
					Strict bool
					Schema map[string]any
				} `json:"json_schema"`
			} `json:"response_format"`
			Choice struct {
				Type     string
				Function struct{ Name string }
			} `json:"tool_choice"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if len(body.Tools) != 1 || body.Tools[0].Type != "function" || body.Tools[0].Function.Name != "echo" || !body.Tools[0].Function.Strict || body.Tools[0].Function.Parameters.Type != "object" || body.Tools[0].Function.Parameters.AdditionalProperties == nil || *body.Tools[0].Function.Parameters.AdditionalProperties {
			t.Errorf("bad tool: %+v", body.Tools)
		}
		if body.Format.Type != "json_schema" || body.Format.Schema.Name != "answer" || !body.Format.Schema.Strict || body.Format.Schema.Schema["type"] != "object" || body.Choice.Function.Name != "echo" {
			t.Errorf("bad options: %+v", body)
		}
		io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"{}"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	client, err := openrouter.NewClient(openrouter.ClientConfig{Connection: provider.EnvironmentConnection(), BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	schema := map[string]any{"type": "object", "properties": map[string]any{}}
	m, err := client.SelectModel(openrouter.ModelConfig{Model: "test", Options: openrouter.Options{StrictTools: new(true), ToolChoice: &openrouter.ToolChoice{Type: "function", Name: "echo"}, ResponseFormat: &openrouter.TextFormat{Type: "json_schema", JSONSchema: &openrouter.JSONSchema{Name: "answer", Schema: schema, Strict: new(true)}}}})
	if err != nil {
		t.Fatal(err)
	}
	schema["type"] = "mutated"
	tool, err := model.NewToolDefinition(model.ToolDefinitionInput{Name: "echo", Parameters: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Generate(t.Context(), model.NewRequest(model.RequestInput{Tools: []model.ToolDefinition{tool}})); err != nil {
		t.Fatal(err)
	}
}

func TestFinishReasons(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "key")
	for _, tc := range []struct {
		finish string
		want   model.StopReason
		fail   bool
	}{{"stop", model.Complete, false}, {"length", model.OutputLimit, false}, {"content_filter", model.Blocked, false}, {"tool_calls", "", true}, {"error", "", true}, {"future", "", true}} {
		t.Run(tc.finish, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"text"},"finish_reason":%q}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`, tc.finish)
			}))
			defer server.Close()
			client, err := openrouter.NewClient(openrouter.ClientConfig{Connection: provider.EnvironmentConnection(), BaseURL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			m, err := client.SelectModel(openrouter.ModelConfig{Model: "test"})
			if err != nil {
				t.Fatal(err)
			}
			out, err := m.Generate(t.Context(), model.NewRequest(model.RequestInput{}))
			if (err != nil) != tc.fail {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tc.fail && out.StopReason != tc.want {
				t.Fatalf("got %s, want %s", out.StopReason, tc.want)
			}
			reported := model.TokenCount{Known: true, Tokens: 3, Provider: "openrouter", Model: "test", Source: "reported_usage", Accuracy: "reported"}
			if out.Metadata.StopReason != tc.finish || out.InputTokenCount == nil || *out.InputTokenCount != reported {
				t.Fatalf("envelope: metadata %+v, input count %+v", out.Metadata, out.InputTokenCount)
			}
		})
	}
}
