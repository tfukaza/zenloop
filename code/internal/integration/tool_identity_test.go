package integration_test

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

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

type identityAdapter struct {
	name     string
	newModel func(string, string) (model.Model, error)
	response string
}

// identityAdapters returns each adapter with a native reply that calls echo
// under a call ID the SDK must not expose as its own.
func identityAdapters(t testing.TB) []identityAdapter {
	const args = `{"n":9007199254740993,"decimal":1.2300e+09}`
	return []identityAdapter{
		{"openai", func(id, url string) (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "test"), BaseURL: url}, openai.ModelConfig{Model: id})
		}, fmt.Sprintf(`{"status":"completed","output":[{"type":"reasoning","encrypted_content":"never-transfer","summary":[{"text":"private-thought"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"visible answer"}],"future":"native-only"},{"type":"function_call","call_id":"unsafe|id","name":"echo","arguments":%q}]}`, args)},
		{"anthropic", func(id, url string) (model.Model, error) {
			return bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(t, "test"), BaseURL: url}, anthropic.ModelConfig{Model: id})
		}, fmt.Sprintf(`{"stop_reason":"tool_use","content":[{"type":"thinking","thinking":"private-thought","signature":"never-transfer"},{"type":"text","text":"visible answer","future":"native-only"},{"type":"tool_use","id":"unsafe|id","name":"echo","input":%s}]}`, args)},
		{"google", func(id, url string) (model.Model, error) {
			return bindGoogleModel(google.ClientConfig{Connection: testConnection(t, "test"), BaseURL: url}, google.ModelConfig{Model: id})
		}, fmt.Sprintf(`{"status":"requires_action","steps":[{"type":"thought","signature":"never-transfer","summary":[{"type":"text","text":"private-thought"}]},{"type":"model_output","content":[{"type":"text","text":"visible answer"}],"future":"native-only"},{"type":"function_call","id":"unsafe|id","name":"echo","arguments":%s}]}`, args)},
		{"inception", func(id, url string) (model.Model, error) {
			return bindInceptionModel(inception.ClientConfig{Connection: testConnection(t, "test"), BaseURL: url}, inception.ModelConfig{Model: id})
		}, fmt.Sprintf(`{"reasoning_summary":{"content":"private-thought"},"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"visible answer","future":"native-only","tool_calls":[{"id":"unsafe|id","type":"function","function":{"name":"echo","arguments":%q}}]}}]}`, args)},
	}
}

func TestAgentReadableIdentityPreservesProviderCorrelation(t *testing.T) {
	completed := map[string]string{
		"openai":    `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`,
		"anthropic": `{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}`,
		"google":    `{"status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"done"}]}]}`,
		"inception": `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"done"}}]}`,
	}
	for _, adapter := range identityAdapters(t) {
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
			assertEnvelopeCallIDs(t, second, invokedID)
			if call, result := nativeCorrelationIDs(t, second, adapter.name); call != "unsafe|id" || result != call {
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
			if strings.Contains(string(first), session.ID()) {
				t.Fatalf("default request included agent identity: %s", firstBody[field])
			}
			if adapter.name != "inception" && !reflect.DeepEqual(firstBody[field], secondBody[field]) {
				t.Fatal("system guidance changed between requests")
			}
			if !strings.Contains(string(second), "native-only") || adapter.name != "inception" && !strings.Contains(string(second), "never-transfer") {
				t.Fatal("native replay fields lost")
			}
		})
	}
}

func nativeCorrelationIDs(t *testing.T, raw []byte, vendor string) (string, string) {
	t.Helper()
	var body any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	var callID, resultID string
	var walk func(any)
	walk = func(value any) {
		switch v := value.(type) {
		case []any:
			for _, child := range v {
				walk(child)
			}
		case map[string]any:
			kind, _ := v["type"].(string)
			switch kind {
			case "function_call":
				key := "id"
				if vendor == "openai" {
					key = "call_id"
				}
				callID, _ = v[key].(string)
			case "tool_use":
				callID, _ = v["id"].(string)
			case "function_call_output", "function_result":
				resultID, _ = v["call_id"].(string)
			case "tool_result":
				resultID, _ = v["tool_use_id"].(string)
			case "function":
				if _, ok := v["function"]; ok {
					if id, ok := v["id"].(string); ok {
						callID = id
					}
				}
			}
			if v["role"] == "tool" {
				resultID, _ = v["tool_call_id"].(string)
			}
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(body)
	return callID, resultID
}

// assertEnvelopeCallIDs inspects JSON payload strings independently of native wire IDs.
func assertEnvelopeCallIDs(t *testing.T, raw []byte, want ...string) {
	t.Helper()
	var body any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	var got []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			for _, x := range v {
				walk(x)
			}
		case string:
			var envelope map[string]json.RawMessage
			if json.Unmarshal([]byte(v), &envelope) == nil && envelope["data"] != nil && envelope["error"] != nil {
				var id string
				if err := json.Unmarshal(envelope["call_id"], &id); err != nil {
					t.Errorf("missing public call ID in envelope %s", v)
				}
				got = append(got, id)
			}
		}
	}
	walk(body)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("envelope call IDs %v, want %v", got, want)
	}
}
