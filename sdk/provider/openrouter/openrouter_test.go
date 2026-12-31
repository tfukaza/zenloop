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
	native := `{"type":"reasoning", "summary":[{"type":"summary_text","text":"Thinking"}],"encrypted_content":"opaque","unknown":9007199254740993}`
	call := `{"type":"function_call","call_id":"call","name":"echo","arguments":"{}","future":true}`
	var requests [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/responses" || r.Header.Get("Authorization") != "Bearer router-key" {
			t.Errorf("bad request: %s %s %s", r.Method, r.URL, r.Header.Get("Authorization"))
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		requests = append(requests, body)
		if len(requests) == 1 {
			fmt.Fprintf(w, `{"id":"reply","model":"resolved-model","status":"completed","output":[%s,%s],"usage":{"input_tokens":12,"output_tokens":8,"total_tokens":20,"output_tokens_details":{"reasoning_tokens":0},"input_tokens_details":{"cached_tokens":5}}}`, native, call)
		} else {
			io.WriteString(w, `{"status":"completed","output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"Summary"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done"}]}]}`)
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
		Input     []json.RawMessage
	}
	if err := json.Unmarshal(requests[1], &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Provider.Only[0] != "chosen" || wire.Provider.AllowFallbacks == nil || *wire.Provider.AllowFallbacks || wire.Reasoning.Effort != "high" || wire.Parallel == nil || *wire.Parallel {
		t.Fatalf("bad frozen options: %s", requests[1])
	}
	if string(wire.Input[1]) != native {
		t.Fatalf("native replay changed: %s", wire.Input[1])
	}
	var contextMessage struct{ Role, Content string }
	if err := json.Unmarshal(wire.Input[4], &contextMessage); err != nil || contextMessage.Role != "developer" || contextMessage.Content != developer.Text() {
		t.Fatalf("portable runtime context changed: %s, %v", wire.Input[4], err)
	}
	var resultItem struct {
		Type, Output string
		CallID       string `json:"call_id"`
	}
	if err := json.Unmarshal(wire.Input[3], &resultItem); err != nil || resultItem.Type != "function_call_output" || resultItem.CallID != "call" || resultItem.Output != tool.ToolResults().At(0).Envelope() {
		t.Fatalf("bad result item: %s (%v)", wire.Input[3], err)
	}
	oldReplay := model.NewReplay("openrouter", "configured-model", server.URL, []model.JSON{model.NewJSON([]byte(`{"role":"assistant"}`))})
	if _, err := m.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: []model.Message{first.Message.WithReplay(oldReplay)}})); !errors.Is(err, openrouter.ErrIncompatibleReplay) {
		t.Fatalf("accepted legacy replay: %v", err)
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
	for _, body := range []string{`{"error":{"code":429,"message":"limited"}}`, `{"status":"failed","error":{"code":"unavailable","message":"failed"}}`, `{}`, `{"status":"completed","output":[{"type":"message","role":"user"}]}`, `{"status":"completed","output":[{"type":"function_call","name":"echo","arguments":"{}"}]}`} {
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
	for _, kind := range []string{"image_generation_call", "audio", "computer_call"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("OPENROUTER_API_KEY", "key")
			native := `{"type":` + fmt.Sprintf("%q", kind) + `,"future":true}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"status":"completed","output":[%s]}`, native)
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
		if r.URL.String() != "https://openrouter.ai/api/v1/responses" {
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
				Type, Name string
				Strict     bool
				Parameters struct {
					Type                 string
					AdditionalProperties *bool `json:"additionalProperties"`
				}
			}
			Text struct {
				Format struct {
					Type, Name string
					Strict     bool
					Schema     map[string]any
				}
			}
			Choice struct{ Type, Name string } `json:"tool_choice"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if len(body.Tools) != 1 || body.Tools[0].Type != "function" || body.Tools[0].Name != "echo" || !body.Tools[0].Strict || body.Tools[0].Parameters.Type != "object" || body.Tools[0].Parameters.AdditionalProperties == nil || *body.Tools[0].Parameters.AdditionalProperties {
			t.Errorf("bad tool: %+v", body.Tools)
		}
		if body.Text.Format.Type != "json_schema" || body.Text.Format.Name != "answer" || !body.Text.Format.Strict || body.Text.Format.Schema["type"] != "object" || body.Choice.Name != "echo" {
			t.Errorf("bad options: %+v", body)
		}
		io.WriteString(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"{}"}]}]}`)
	}))
	defer server.Close()
	client, err := openrouter.NewClient(openrouter.ClientConfig{Connection: provider.EnvironmentConnection(), BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	schema := map[string]any{"type": "object", "properties": map[string]any{}}
	m, err := client.SelectModel(openrouter.ModelConfig{Model: "test", Options: openrouter.Options{StrictTools: new(true), ToolChoice: &openrouter.ToolChoice{Type: "function", Name: "echo"}, Text: &openrouter.TextOptions{Format: &openrouter.TextFormat{Type: "json_schema", Name: "answer", Schema: schema, Strict: new(true)}}}})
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

func TestResponseStatus(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "key")
	for _, tc := range []struct {
		status, reason string
		want           model.StopReason
		fail           bool
	}{{"completed", "", model.Complete, false}, {"incomplete", "max_output_tokens", model.OutputLimit, false}, {"incomplete", "content_filter", model.Blocked, false}, {"failed", "", "", true}, {"future", "", "", true}} {
		t.Run(tc.status+tc.reason, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"status":%q,"incomplete_details":{"reason":%q},"output":[],"usage":{"input_tokens":3,"output_tokens":2}}`, tc.status, tc.reason)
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
			if out.Metadata.StopReason != tc.status || out.InputTokenCount == nil || *out.InputTokenCount != reported {
				t.Fatalf("envelope: metadata %+v, input count %+v", out.Metadata, out.InputTokenCount)
			}
		})
	}
}
