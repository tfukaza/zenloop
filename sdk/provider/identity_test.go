package provider_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestAgentReadableIdentityPreservesProviderCorrelation(t *testing.T) {
	completed := map[string]string{
		"openai":    `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`,
		"anthropic": `{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}`,
		"google":    `{"status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"done"}]}]}`,
		"inception": `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"done"}}]}`,
	}
	for _, adapter := range historyAdapters(t) {
		t.Run(adapter.name, func(t *testing.T) {
			received := make(chan []byte, 2)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var raw json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
					t.Error(err)
					http.Error(w, "invalid request", 400)
					return
				}
				n := requests.Add(1)
				if n > 2 {
					t.Error("unexpected extra generation")
					http.Error(w, "extra generation", 500)
					return
				}
				received <- raw
				if n == 1 {
					fmt.Fprint(w, adapter.response)
				} else {
					fmt.Fprint(w, completed[adapter.name])
				}
			}))
			defer server.Close()
			m, err := adapter.newModel("model", server.URL)
			if err != nil {
				t.Fatal(err)
			}
			var invokedID string
			echo := tooltest.Fixture{Spec: tool.Definition{Name: "echo", Parameters: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "number"}, "decimal": map[string]any{"type": "number"}}}, OutputSchema: tool.TextSchema()}, Fn: func(ctx tool.Context, _ json.RawMessage) (json.RawMessage, error) {
				invokedID = ctx.CallID
				return tool.Text("echoed"), nil
			}}
			session, err := sdk.NewSession(t.Context(), &sdk.Agent{Name: "worker", Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{echo}}, sdk.SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close(context.Background())
			err = session.Start("echo")
			if err != nil {
				t.Fatal(err)
			}
			result, err := session.Wait(t.Context())
			if err != nil || result.Text != "done" {
				t.Fatalf("task result: %+v %v", result, err)
			}
			if requests.Load() != 2 {
				t.Fatalf("model requests=%d", requests.Load())
			}
			first, second := <-received, <-received
			if !strings.HasPrefix(invokedID, "echo-") || invokedID == "unsafe|id" {
				t.Fatalf("tool identity=%q", invokedID)
			}
			assertEnvelopeIDs(t, second, invokedID)
			if call, result := portableIDs(t, second, adapter.name); call != "unsafe|id" || result != call {
				t.Fatalf("native correlation changed: %q %q", call, result)
			}
			history := session.History()
			if history.Len() != 4 || history.At(1).ToolCalls().At(0).ID() != invokedID || history.At(1).ToolCalls().At(0).ProviderID() != "unsafe|id" || history.At(2).ToolResults().At(0).CallID() != invokedID {
				t.Fatalf("retained identity mismatch: %+v", history)
			}
			var firstBody, secondBody map[string]json.RawMessage
			if err := json.Unmarshal(first, &firstBody); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(second, &secondBody); err != nil {
				t.Fatal(err)
			}
			field := "instructions"
			switch adapter.name {
			case "anthropic":
				field = "system"
			case "google":
				field = "system_instruction"
			case "inception":
				field = "messages"
			}
			if !strings.Contains(string(firstBody[field]), session.ID()) {
				t.Fatalf("initial system input lacks identity: %s", firstBody[field])
			}
			if adapter.name != "inception" && !reflect.DeepEqual(firstBody[field], secondBody[field]) {
				t.Fatal("agent identity changed between requests")
			}
			if !strings.Contains(string(second), "native-only") || adapter.name != "inception" && !strings.Contains(string(second), "never-transfer") {
				t.Fatal("native replay fields lost")
			}
		})
	}
}
