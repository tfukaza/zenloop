package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
)

func TestProviderCountingPreservesNativeInput(t *testing.T) {
	for _, a := range adapters(t) {
		if a.name == "google" {
			continue
		}
		t.Run(a.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var response map[string]json.RawMessage
			if err := json.Unmarshal([]byte(a.initial), &response); err != nil {
				t.Fatal(err)
			}
			key := "output"
			if a.name == "anthropic" {
				key = "content"
			}
			var native []json.RawMessage
			if err := json.Unmarshal(response[key], &native); err != nil {
				t.Fatal(err)
			}
			var thought, call map[string]json.RawMessage
			if err := json.Unmarshal(native[0], &thought); err != nil {
				t.Fatal(err)
			}
			thought["future_nested"] = json.RawMessage(`{"number":9007199254740993,"blank":"","array":[]}`)
			if a.name == "anthropic" {
				thought["thinking"] = json.RawMessage(`""`)
			}
			native[0] = marshalCountingValue(t, thought)
			callIndex := 1
			if a.name == "anthropic" {
				callIndex = 2
			}
			if err := json.Unmarshal(native[callIndex], &call); err != nil {
				t.Fatal(err)
			}
			if a.name == "openai" {
				call["arguments"] = marshalCountingValue(t, `{"number":9007199254740993}`)
			} else {
				call["input"] = json.RawMessage(`{"number":9007199254740993}`)
			}
			native[callIndex] = marshalCountingValue(t, call)
			response[key] = marshalCountingValue(t, native)
			reply := marshalCountingValue(t, response)
			bodies := make(chan map[string]json.RawMessage, 1)
			var generated, counted atomic.Int32
			countPath := "/v1/responses/input_tokens"
			if a.name == "anthropic" {
				countPath = "/v1/messages/count_tokens"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case a.path:
					generated.Add(1)
					w.Write(reply)
				case countPath:
					if counted.Add(1) != 1 {
						t.Error("unexpected additional counting request")
						http.Error(w, "unexpected additional request", http.StatusBadRequest)
						return
					}
					var body map[string]json.RawMessage
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						http.Error(w, "bad JSON", http.StatusBadRequest)
						return
					}
					bodies <- body
					fmt.Fprint(w, `{"input_tokens":42,"object":"response.input_tokens"}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			m, err := a.new(server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			request := model.NewRequest(model.RequestInput{SystemPrompt: "guidance", Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})}})
			out, err := m.Generate(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			next := request.Input()
			next.Messages = append(next.Messages, out.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call_1", Name: "echo", Data: json.RawMessage("{\"text\":\"result\"}")}), model.NewToolResult(model.ToolResultInput{CallID: "call_2", Name: "missing", Data: json.RawMessage("{\"text\":\"unavailable\"}"), Error: &model.ToolError{Message: "tool failed"}})}}))
			request = model.NewRequest(next)
			count, err := m.(model.InputTokenCounter).CountInputTokens(ctx, request)
			if err != nil || !count.Known || count.Tokens != 42 || count.Provider != a.name || count.Model != "fake" {
				t.Fatalf("count: %+v %v", count, err)
			}
			var body map[string]json.RawMessage
			select {
			case body = <-bodies:
			case <-ctx.Done():
				t.Fatal("counting request was not captured")
			}
			for _, field := range []string{"max_tokens", "max_output_tokens"} {
				if _, present := body[field]; present {
					t.Errorf("generation field %q leaked into counting", field)
				}
			}
			var replay []json.RawMessage
			if a.name == "openai" {
				if err := json.Unmarshal(body["input"], &replay); err != nil {
					t.Fatalf("counting input: %s: %v", marshalCountingValue(t, body), err)
				}
				if len(replay) != 1+len(native)+2 {
					t.Fatal("counting omitted conversation input")
				}
				var user struct{ Role, Content string }
				if err := json.Unmarshal(replay[0], &user); err != nil {
					t.Fatal(err)
				}
				if user.Role != "user" || user.Content != "question" || string(body["instructions"]) != `"guidance"` {
					t.Fatalf("counting changed user/system input: %s", marshalCountingValue(t, body))
				}
				wantResults := `[{"type":"function_call_output","call_id":"call_1","output":"{\"call_id\":\"call_1\",\"data\":{\"text\":\"result\"},\"error\":null}"},{"type":"function_call_output","call_id":"call_2","output":"{\"call_id\":\"call_2\",\"data\":{\"text\":\"unavailable\"},\"error\":{\"message\":\"tool failed\"}}"}]`
				if !reflect.DeepEqual(decodeCountingValue(t, marshalCountingValue(t, replay[1+len(native):])), decodeCountingValue(t, []byte(wantResults))) {
					t.Fatalf("counting changed tool results: %s", marshalCountingValue(t, replay[1+len(native):]))
				}
				replay = replay[1 : 1+len(native)]
			} else {
				var messages []struct {
					Role    string            `json:"role"`
					Content []json.RawMessage `json:"content"`
				}
				if err := json.Unmarshal(body["messages"], &messages); err != nil {
					t.Fatal(err)
				}
				if len(messages) != 3 {
					t.Fatalf("counting messages: %s", body["messages"])
				}
				wantUser := `[{"type":"text","text":"question"}]`
				wantSystem := `[{"type":"text","text":"guidance"}]`
				if messages[0].Role != "user" || messages[1].Role != "assistant" || messages[2].Role != "user" {
					t.Fatalf("counting changed roles: %s", body["messages"])
				}
				if !reflect.DeepEqual(decodeCountingValue(t, marshalCountingValue(t, messages[0].Content)), decodeCountingValue(t, []byte(wantUser))) {
					t.Fatalf("counting changed user input: %s", marshalCountingValue(t, messages[0].Content))
				}
				if !reflect.DeepEqual(decodeCountingValue(t, body["system"]), decodeCountingValue(t, []byte(wantSystem))) {
					t.Fatalf("counting changed system input: %s", body["system"])
				}
				wantResults := `[{"type":"tool_result","tool_use_id":"call_1","content":[{"type":"text","text":"{\"call_id\":\"call_1\",\"data\":{\"text\":\"result\"},\"error\":null}"}],"is_error":false},{"type":"tool_result","tool_use_id":"call_2","content":[{"type":"text","text":"{\"call_id\":\"call_2\",\"data\":{\"text\":\"unavailable\"},\"error\":{\"message\":\"tool failed\"}}"}],"is_error":true}]`
				if !reflect.DeepEqual(decodeCountingValue(t, marshalCountingValue(t, messages[2].Content)), decodeCountingValue(t, []byte(wantResults))) {
					t.Fatalf("counting changed tool results: %s", marshalCountingValue(t, messages[2].Content))
				}
				replay = messages[1].Content
			}
			if !reflect.DeepEqual(decodeCountingValue(t, marshalCountingValue(t, replay)), decodeCountingValue(t, marshalCountingValue(t, native))) {
				t.Fatalf("counting changed native input:\n got %s\nwant %s", marshalCountingValue(t, replay), marshalCountingValue(t, native))
			}
			if generated.Load() != 1 || counted.Load() != 1 {
				t.Fatalf("requests: generation=%d counting=%d", generated.Load(), counted.Load())
			}
		})
	}
}

func TestProviderCountingRejectsInvalidCounts(t *testing.T) {
	for _, a := range adapters(t) {
		if a.name == "google" {
			continue
		}
		t.Run(a.name, func(t *testing.T) {
			for _, tc := range []struct {
				name, body string
				wantError  bool
				wantTokens int64
			}{
				{"missing", `{}`, true, 0},
				{"null", `{"input_tokens":null}`, true, 0},
				{"negative", `{"input_tokens":-1}`, true, 0},
				{"numeric string", `{"input_tokens":"7"}`, true, 0},
				{"boolean", `{"input_tokens":true}`, true, 0},
				{"exponent", `{"input_tokens":1e3}`, true, 0},
				{"decimal", `{"input_tokens":1.0}`, true, 0},
				{"overflow", `{"input_tokens":9223372036854775808}`, true, 0},
				{"object", `{"input_tokens":{}}`, true, 0},
				{"array", `{"input_tokens":[]}`, true, 0},
				{"zero", `{"input_tokens":0}`, false, 0},
				{"large exact integer", `{"input_tokens":9007199254740993}`, false, 9007199254740993},
			} {
				t.Run(tc.name, func(t *testing.T) {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						fmt.Fprint(w, tc.body)
					}))
					defer server.Close()
					m, err := a.new(server.URL, server.Client())
					if err != nil {
						t.Fatal(err)
					}
					count, err := m.(model.InputTokenCounter).CountInputTokens(context.Background(), model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})}}))
					if tc.wantError {
						if err == nil || count.Known {
							t.Fatalf("invalid count accepted: %+v %v", count, err)
						}
					} else if err != nil || !count.Known || count.Tokens != tc.wantTokens {
						t.Fatalf("valid count changed: %+v %v; want %d", count, err, tc.wantTokens)
					}
				})
			}
		})
	}
}

func marshalCountingValue(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func decodeCountingValue(t *testing.T, raw []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}
