package google_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"encoding/json"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/google"
)

type benchmarkTransport func(*http.Request) (*http.Response, error)

func (f benchmarkTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// BenchmarkGeminiHTTP measures one generation against a deterministic native
// response. Fixed histories are seeded before timing and never grow in the loop.
func BenchmarkGeminiHTTP(b *testing.B) {
	for _, workload := range []struct {
		name                               string
		rounds, inputBytes, reasoningBytes int
	}{
		{"short", 0, 0, 0},
		{"history50", 50, 0, 0},
		{"reasoning128KiB", 0, 0, 128 << 10},
		{"reasoning1MiB", 0, 0, 1 << 20},
		{"context4MiB", 0, 4 << 20, 0},
	} {
		b.Run(workload.name, func(b *testing.B) {
			reply := fmt.Sprintf(`{"id":"reply","model":"fake","status":"completed","steps":[{"type":"thought","signature":"%s","summary":[]},{"type":"model_output","content":[{"type":"text","text":"done"}]}],"usage":{"total_input_tokens":3,"total_output_tokens":2,"total_thought_tokens":1,"total_tokens":6}}`, strings.Repeat("s", workload.reasoningBytes))
			seedRemaining := workload.rounds
			client := &http.Client{Transport: benchmarkTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1beta/interactions" || r.Header.Get("X-Goog-Api-Key") != "test" {
					return nil, fmt.Errorf("unexpected request")
				}
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return nil, err
				}
				if err := r.Body.Close(); err != nil {
					return nil, err
				}
				responseBody := reply
				if seedRemaining > 0 {
					responseBody = fmt.Sprintf(`{"status":"requires_action","steps":[{"type":"thought","signature":"signed","summary":[]},{"type":"function_call","id":"call-%d","name":"echo","arguments":{}}]}`, seedRemaining)
					seedRemaining--
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(responseBody)), Request: r}, nil
			})}
			m, err := bindGoogleModel(google.ClientConfig{Connection: testConnection(b, "test"), HTTPClient: client}, google.ModelConfig{Model: "fake"})
			if err != nil {
				b.Fatal(err)
			}
			req := model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question" + strings.Repeat("x", workload.inputBytes)})},
				Tools: []model.ToolDefinition{testToolDefinition(model.ToolDefinitionInput{Name: "echo", Parameters: map[string]any{"type": "object"}})}}
			for i := 0; i < workload.rounds; i++ {
				seed, err := m.Generate(context.Background(), model.NewRequest(req))
				if err != nil || seed.Message.ToolCalls().Len() != 1 {
					b.Fatalf("seed: %+v %v", seed, err)
				}
				req.Messages = append(req.Messages, seed.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: seed.Message.ToolCalls().At(0).ID(), Name: "echo", Data: json.RawMessage("{\"text\":\"result\"}")})}}), model.NewMessage(model.MessageInput{Role: model.User, Text: "continue"}))
			}
			frozen := model.NewRequest(req)
			b.ReportAllocs()
			for b.Loop() {
				out, err := m.Generate(context.Background(), frozen)
				if err != nil || out.Message.Text() != "done" || out.Usage.TotalTokens != 6 {
					b.Fatalf("generation: %+v %v", out, err)
				}
			}
		})
	}
}
