package inception_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
)

// BenchmarkMercuryHTTP measures one generation with fixed, prebuilt history.
// Setup and any seeded tool rounds are outside the timed loop.
func BenchmarkMercuryHTTP(b *testing.B) {
	for _, scenario := range []struct {
		name                               string
		rounds, summaryBytes, contextBytes int
	}{
		{name: "short"},
		{name: "history50", rounds: 50},
		{name: "summary128KiB", summaryBytes: 128 << 10},
		{name: "context4MiB", contextBytes: 4 << 20},
	} {
		b.Run(scenario.name, func(b *testing.B) {
			reply := complete("done")
			if scenario.summaryBytes > 0 {
				var envelope map[string]any
				if err := json.Unmarshal([]byte(reply), &envelope); err != nil {
					b.Fatal(err)
				}
				envelope["reasoning_summary"] = map[string]any{"content": strings.Repeat("x", scenario.summaryBytes), "status": "complete"}
				encoded, err := json.Marshal(envelope)
				if err != nil {
					b.Fatal(err)
				}
				reply = string(encoded)
			}
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					b.Error(err)
				}
				w.Header().Set("Content-Type", "application/json")
				n := calls.Add(1)
				if n <= int64(scenario.rounds) {
					fmt.Fprintf(w, `{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[{"id":"call-%d","type":"function","function":{"name":"echo","arguments":"{\"value\":\"hello\"}"}}]}}]}`, n)
					return
				}
				fmt.Fprint(w, reply)
			}))
			defer server.Close()
			m, err := bindInceptionModel(inception.ClientConfig{Connection: testConnection(b, "fake"), BaseURL: server.URL, HTTPClient: server.Client()}, inception.ModelConfig{Model: "fake"})
			if err != nil {
				b.Fatal(err)
			}
			req := model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "hello"})}, Tools: []model.ToolDefinition{testToolDefinition(model.ToolDefinitionInput{Name: "echo", Parameters: map[string]any{"type": "object"}})}}
			for range scenario.rounds {
				out, err := m.Generate(context.Background(), model.NewRequest(req))
				if err != nil {
					b.Fatal(err)
				}
				req.Messages = append(req.Messages, out.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: out.Message.ToolCalls().At(0).ID(), Name: "echo", Data: json.RawMessage("{\"text\":\"hello\"}")})}}))
			}
			if scenario.contextBytes > 0 {
				input := req.Messages[0].Input()
				input.Text = strings.Repeat("x", scenario.contextBytes)
				req.Messages[0] = model.NewMessage(input)
			}
			frozen := model.NewRequest(req)
			b.ReportAllocs()
			for b.Loop() {
				out, err := m.Generate(context.Background(), frozen)
				if err != nil || out.Message.Text() != "done" {
					b.Fatalf("generate: %v", err)
				}
			}
		})
	}
}
