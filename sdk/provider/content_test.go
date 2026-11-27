package provider_test

import (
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

func TestAdaptersProjectToolContentWithoutStructuredSecrets(t *testing.T) {
	t.Setenv("ZENLOOP_CONTENT_KEY", "test")
	for _, vendor := range []string{"openai", "anthropic", "google", "inception"} {
		t.Run(vendor, func(t *testing.T) {
			result := model.NewToolResult(model.ToolResultInput{CallID: "public", ProviderID: "wire", Name: "remote", Data: json.RawMessage(`{"binary":"secret-base64-payload"}`), Content: []model.ContentPart{{Text: "first"}, {Text: "second"}}, Error: &model.ToolError{Message: "partial failure"}})
			count := 0
			transport := sharedTransport(func(r *http.Request) (*http.Response, error) {
				count++
				b, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				var decoded any
				if err = json.Unmarshal(b, &decoded); err != nil {
					return nil, err
				}
				if strings.Contains(string(b), "secret-base64-payload") || !containsWireString(decoded, result.Envelope()) {
					return nil, fmt.Errorf("incorrect tool projection: %s", b)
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
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply)), Request: r}, nil
			})
			connection := provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_CONTENT_KEY"}}
			client := &http.Client{Transport: transport}
			var m model.Model
			var err error
			switch vendor {
			case "openai":
				m, err = bindOpenAIModel(openai.ClientConfig{Connection: connection, BaseURL: "https://content.invalid", HTTPClient: client}, openai.ModelConfig{Model: "fake"})
			case "anthropic":
				m, err = bindAnthropicModel(anthropic.ClientConfig{Connection: connection, BaseURL: "https://content.invalid", HTTPClient: client}, anthropic.ModelConfig{Model: "fake"})
			case "google":
				m, err = bindGoogleModel(google.ClientConfig{Connection: connection, BaseURL: "https://content.invalid", HTTPClient: client}, google.ModelConfig{Model: "fake"})
			case "inception":
				m, err = bindInceptionModel(inception.ClientConfig{Connection: connection, BaseURL: "https://content.invalid", HTTPClient: client}, inception.ModelConfig{Model: "fake"})
			}
			if err != nil {
				t.Fatal(err)
			}
			request := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "public", ProviderID: "wire", Name: "remote", Arguments: json.RawMessage(`{}`)})}}), model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{result}}), model.NewMessage(model.MessageInput{Role: model.User, Text: "background completion", BackgroundResults: []model.ToolResult{result}})}})
			if _, err = m.Generate(context.Background(), request); err != nil {
				t.Fatal(err)
			}
			if count != 1 {
				t.Fatalf("requests=%d", count)
			}
		})
	}
}
