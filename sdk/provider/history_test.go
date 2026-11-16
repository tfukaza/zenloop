package provider_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

type historyAdapter struct {
	name     string
	newModel func(string, string) (model.Model, error)
	response string
}

func historyAdapters(t testing.TB) []historyAdapter {
	const args = `{"n":9007199254740993,"decimal":1.2300e+09}`
	return []historyAdapter{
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

func TestPortableHistoryAcrossAdapters(t *testing.T) {
	for _, source := range historyAdapters(t) {
		t.Run(source.name, func(t *testing.T) {
			sourceRequests := make(chan []byte, 4)
			sourceServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var raw json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
					t.Error(err)
				}
				sourceRequests <- raw
				fmt.Fprint(w, source.response)
			}))
			defer sourceServer.Close()
			sourceModel, err := source.newModel("original", sourceServer.URL)
			if err != nil {
				t.Fatal(err)
			}
			user := model.NewMessage(model.MessageInput{Role: model.User, Text: "task"})
			response, err := sourceModel.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: []model.Message{user}}))
			if err != nil {
				t.Fatal(err)
			}
			{
				input := response.Message.Input()
				call := input.ToolCalls[0]
				input.ToolCalls[0] = call.WithIdentity("echo-calm-blue-otter-1", call.ID())
				response.Message = model.NewMessage(input)
			}
			history := []model.Message{user, response.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "echo-calm-blue-otter-1", Name: "echo", Data: json.RawMessage("{\"text\":\"result\"}")})}})}
			before := slices.Clone(history)
			<-sourceRequests
			if _, err := sourceModel.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: history})); err != nil {
				t.Fatal(err)
			}
			originalWire := <-sourceRequests
			assertEnvelopeIDs(t, originalWire, "echo-calm-blue-otter-1")
			if call, result := portableIDs(t, originalWire, source.name); call != "unsafe|id" || result != call {
				t.Fatalf("native correlation lost: %q %q", call, result)
			}
			replacement, err := source.newModel("other-model", sourceServer.URL)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := replacement.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: history})); err != nil {
				t.Fatal(err)
			}
			if raw := <-sourceRequests; bytes.Contains(raw, []byte("native-only")) {
				t.Fatal("same-endpoint model change reused native replay")
			}

			for _, target := range historyAdapters(t) {
				t.Run(target.name, func(t *testing.T) {
					received := make(chan []byte, 4)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						var body json.RawMessage
						if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
							t.Error(err)
						}
						received <- body
						if strings.HasSuffix(r.URL.Path, "count_tokens") {
							fmt.Fprint(w, `{"input_tokens":42}`)
						} else if strings.HasSuffix(r.URL.Path, "input_tokens") {
							fmt.Fprint(w, `{"input_tokens":42}`)
						} else {
							fmt.Fprint(w, target.response)
						}
					}))
					defer server.Close()
					selectedID := "replacement"
					if target.name == source.name {
						selectedID = "original"
					}
					selected, err := target.newModel(selectedID, server.URL)
					if err != nil {
						t.Fatal(err)
					}
					converted, err := selected.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: history}))
					if err != nil {
						t.Fatal(err)
					}
					raw := <-received
					assertEnvelopeIDs(t, raw, "echo-calm-blue-otter-1")
					for _, bad := range []string{"private-thought", "never-transfer", "native-only", "unsafe|id"} {
						if bytes.Contains(raw, []byte(bad)) {
							t.Errorf("incompatible data transferred: %s in %s", bad, raw)
						}
					}
					for _, want := range []string{"visible answer", "result", "9007199254740993", "1.2300e+09"} {
						if !bytes.Contains(raw, []byte(want)) {
							t.Errorf("lost %q in %s", want, raw)
						}
					}
					callID, resultID := portableIDs(t, raw, target.name)
					if callID == "" || callID != resultID {
						t.Fatalf("unpaired IDs %q %q: %s", callID, resultID, raw)
					}
					if counter, ok := selected.(model.InputTokenCounter); ok && (target.name == "anthropic" || target.name == "openai") {
						if _, err := counter.CountInputTokens(t.Context(), model.NewRequest(model.RequestInput{Messages: history})); err != nil {
							t.Fatal(err)
						}
						counted := <-received
						var generated, preflight map[string]json.RawMessage
						json.Unmarshal(raw, &generated)
						json.Unmarshal(counted, &preflight)
						key := "input"
						if target.name == "anthropic" {
							key = "messages"
						}
						if !bytes.Equal(generated[key], preflight[key]) {
							t.Fatal("count and generation histories differ")
						}
					}
					if !reflect.DeepEqual(history, before) {
						t.Fatal("history mutated by adapter")
					}
					{
						input := converted.Message.Input()
						call := input.ToolCalls[0]
						input.ToolCalls[0] = call.WithIdentity("echo-brave-red-fox-2", call.ID())
						converted.Message = model.NewMessage(input)
					}
					mixed := append(slices.Clone(history), converted.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "echo-brave-red-fox-2", Name: "echo", Data: json.RawMessage("{\"text\":\"mixed result\"}")})}}))
					if _, err := sourceModel.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: mixed})); err != nil {
						t.Fatal(err)
					}
					mixedWire := <-sourceRequests
					if bytes.Count(mixedWire, []byte("native-only")) != 1 {
						t.Fatalf("mixed switchback lost compatible replay or retained foreign data: %s", mixedWire)
					}
					assertEnvelopeIDs(t, mixedWire, "echo-calm-blue-otter-1", "echo-brave-red-fox-2")
					mixedBefore := slices.Clone(mixed)
					if _, err := sourceModel.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: mixed})); err != nil {
						t.Fatal(err)
					}
					if repeated := <-sourceRequests; !bytes.Equal(repeated, mixedWire) || !reflect.DeepEqual(mixed, mixedBefore) {
						t.Fatal("repeated serialization changed IDs or source history")
					}
				})
			}
			// Returning to the producing model must still use the original opaque replay.
			if _, err := sourceModel.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: history})); err != nil {
				t.Fatal(err)
			}
			if raw := <-sourceRequests; !bytes.Equal(raw, originalWire) {
				t.Fatal("switchback did not restore exact original wire replay")
			}
			if !reflect.DeepEqual(history, before) {
				t.Fatal("switchback changed source history")
			}
		})
	}
}

func portableIDs(t *testing.T, raw []byte, vendor string) (string, string) {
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

// assertEnvelopeIDs inspects JSON payload strings independently of native wire IDs.
func assertEnvelopeIDs(t *testing.T, raw []byte, want ...string) {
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
