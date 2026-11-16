package anthropic_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// BenchmarkAnthropicHTTP measures one complete Generate call against a fixed fake.
// History construction is outside the timed loop and uses the real adapter.
func BenchmarkAnthropicHTTP(b *testing.B) {
	for _, tc := range []struct {
		name                            string
		rounds, signature, contextBytes int
	}{
		{name: "short"},
		{name: "history50", rounds: 50},
		{name: "reasoning128KiB", signature: 128 << 10},
		{name: "reasoning1MiB", signature: 1 << 20},
		{name: "context4MiB", contextBytes: 4 << 20},
	} {
		b.Run(tc.name, func(b *testing.B) {
			seed := true
			signature := strings.Repeat("a", tc.signature)
			final := fmt.Sprintf(`{"id":"message","type":"message","role":"assistant","model":"fake","stop_reason":"end_turn","content":[{"type":"thinking","thinking":"","signature":%q},{"type":"text","text":"done"}],"usage":{"input_tokens":3,"output_tokens":2}}`, signature)
			client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
					return nil, fmt.Errorf("unexpected endpoint")
				}
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return nil, err
				}
				body := final
				if seed {
					body = `{"id":"seed","type":"message","role":"assistant","model":"fake","stop_reason":"tool_use","content":[{"type":"tool_use","id":"call","name":"echo","input":{}}],"usage":{"input_tokens":3,"output_tokens":2}}`
				}
				return reply(r, body), nil
			})}
			m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(b, "fake"), BaseURL: "https://benchmark.invalid", HTTPClient: client}, anthropic.ModelConfig{Model: "fake"})
			if err != nil {
				b.Fatal(err)
			}
			req := model.RequestInput{SystemPrompt: "benchmark", Tools: []model.ToolDefinition{testToolDefinition(model.ToolDefinitionInput{Name: "echo", Description: "Echo.", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}})}}
			for range tc.rounds {
				user := model.NewMessage(model.MessageInput{Role: model.User, Text: strings.Repeat("x", 256)})
				out, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{Messages: []model.Message{user}}))
				if err != nil || out.Message.ToolCalls().Len() != 1 {
					b.Fatalf("seed: %+v %v", out, err)
				}
				req.Messages = append(req.Messages, user, out.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "echo", Data: tool.Text(strings.Repeat("y", 4096))})}}))
			}
			req.Messages = append(req.Messages, model.NewMessage(model.MessageInput{Role: model.User, Text: "finish" + strings.Repeat("x", tc.contextBytes)}))
			seed = false
			frozen := model.NewRequest(req)
			b.ReportAllocs()
			for b.Loop() {
				out, err := m.Generate(context.Background(), frozen)
				if err != nil || out.StopReason != model.Complete {
					b.Fatalf("generate: %+v %v", out, err)
				}
			}
		})
	}
}
