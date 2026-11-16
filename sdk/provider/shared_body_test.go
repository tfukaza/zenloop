package provider_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

type sharedTransport func(*http.Request) (*http.Response, error)

func (f sharedTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAdaptersShareMixedPreparedHistory(t *testing.T) {
	t.Setenv("ZENLOOP_SHARED_ADAPTER_KEY", "test")
	for _, vendor := range []string{"openai", "anthropic", "google", "inception"} {
		t.Run(vendor, func(t *testing.T) {
			const endpoint = "https://shared.invalid"
			text := "source\n日本語\"\\<tag>&"
			const system = "system\n日本語\"\\<tag>&"
			const assistant = "portable assistant\n日本語\"\\<tag>&"
			native := ` { "type":"function_call", "id":"wire-call", "name":"echo", "arguments":{}, "future":1.2300e+09 } `
			switch vendor {
			case "openai":
				native = ` { "type":"function_call", "call_id":"wire-call", "name":"echo", "arguments":"{}", "future":1.2300e+09 } `
			case "anthropic":
				native = ` { "type":"tool_use", "id":"wire-call", "name":"echo", "input":{}, "future":1.2300e+09 } `
			case "inception":
				native = ` { "role":"assistant", "content":null, "tool_calls":[{"id":"wire-call","type":"function","function":{"name":"echo","arguments":"{}"}}], "future":1.2300e+09 } `
			}
			connection := provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_SHARED_ADAPTER_KEY"}}
			var expectedEnvelope string
			calls := 0
			client := &http.Client{Transport: sharedTransport(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				calls++
				data, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				if r.ContentLength != int64(len(data)) || r.GetBody == nil {
					return nil, fmt.Errorf("missing length/replay")
				}
				if !bytes.Contains(data, []byte(native)) {
					return nil, fmt.Errorf("native lexical bytes changed: %s", data)
				}
				var decoded any
				if err := json.Unmarshal(data, &decoded); err != nil {
					return nil, err
				}
				if !containsWireString(decoded, text) || !containsWireString(decoded, expectedEnvelope) || !containsWireString(decoded, system) || !containsWireString(decoded, assistant) {
					return nil, fmt.Errorf("text or result changed: %s", data)
				}
				reply := `{"status":"completed","output":[],"usage":{}}`
				switch vendor {
				case "anthropic":
					reply = `{"type":"message","role":"assistant","content":[],"stop_reason":"end_turn","usage":{}}`
				case "google":
					reply = `{"status":"completed","steps":[],"usage":{}}`
				case "inception":
					reply = `{"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`
				}
				if strings.Contains(r.URL.Path, "input_tokens") || strings.Contains(r.URL.Path, "count_tokens") {
					reply = `{"input_tokens":9}`
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply)), Request: r}, nil
			})}
			var m model.Model
			var err error
			switch vendor {
			case "openai":
				m, err = bindOpenAIModel(openai.ClientConfig{Connection: connection, BaseURL: endpoint, HTTPClient: client}, openai.ModelConfig{Model: "fake"})
			case "anthropic":
				m, err = bindAnthropicModel(anthropic.ClientConfig{Connection: connection, BaseURL: endpoint, HTTPClient: client}, anthropic.ModelConfig{Model: "fake"})
			case "google":
				m, err = bindGoogleModel(google.ClientConfig{Connection: connection, BaseURL: endpoint, HTTPClient: client}, google.ModelConfig{Model: "fake"})
			case "inception":
				m, err = bindInceptionModel(inception.ClientConfig{Connection: connection, BaseURL: endpoint, HTTPClient: client}, inception.ModelConfig{Model: "fake"})
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, raw := range []json.RawMessage{json.RawMessage(`{"text":"code\n日本語","n":9007199254740993}`), json.RawMessage(" { \"text\" : \"kept spacing\" } "), json.RawMessage("{")} {
				result := model.NewToolResult(model.ToolResultInput{CallID: "public-call", Name: "echo", Data: raw})
				expectedEnvelope = result.Envelope()
				request := model.NewRequest(model.RequestInput{SystemPrompt: system, Messages: []model.Message{
					model.NewMessage(model.MessageInput{Role: model.User, Text: text}),
					model.NewMessage(model.MessageInput{Role: model.Assistant, Text: assistant}),
					model.NewMessage(model.MessageInput{Role: model.Assistant, Replay: model.NewReplay(vendor, "fake", endpoint, []model.JSON{model.NewJSON([]byte(native))}), ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "public-call", ProviderID: "wire-call", Name: "echo", Arguments: json.RawMessage(`{}`)})}}),
					model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{result}}),
				}})
				before := request
				for range 2 {
					if _, err := m.Generate(t.Context(), request); err != nil {
						t.Fatal(err)
					}
				}
				if vendor == "openai" || vendor == "anthropic" {
					counter := m.(interface {
						CountInputTokens(context.Context, model.Request) (model.TokenCount, error)
					})
					if _, err := counter.CountInputTokens(t.Context(), request); err != nil {
						t.Fatal(err)
					}
				}
				if !request.Equal(before) || result.Data().String() != string(raw) {
					t.Fatal("request changed retained history")
				}
			}
			expectedCalls := 6
			if vendor == "openai" || vendor == "anthropic" {
				expectedCalls = 9
			}
			if calls != expectedCalls {
				t.Fatalf("calls %d want %d", calls, expectedCalls)
			}
		})
	}
}
func containsWireString(value any, want string) bool {
	switch value := value.(type) {
	case string:
		return value == want
	case []any:
		for _, v := range value {
			if containsWireString(v, want) {
				return true
			}
		}
	case map[string]any:
		for _, v := range value {
			if containsWireString(v, want) {
				return true
			}
		}
	}
	return false
}
