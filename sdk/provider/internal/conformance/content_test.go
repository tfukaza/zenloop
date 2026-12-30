package conformance_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/provider/openrouter"
)

func TestAdaptersProjectToolContentWithoutStructuredSecrets(t *testing.T) {
	t.Setenv("ZENLOOP_CONTENT_KEY", "test")
	for _, vendor := range []string{"openai", "anthropic", "google", "inception", "openrouter"} {
		t.Run(vendor, func(t *testing.T) {
			result := model.NewToolResult(model.ToolResultInput{CallID: "public", ProviderID: "wire", Name: "remote", Data: json.RawMessage(`{"binary":"secret-base64-payload"}`), Content: []model.ContentPart{{Text: "first"}, {Text: "second"}}, Error: &model.ToolError{Message: "partial failure"}})
			count := 0
			transport := providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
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
				case "inception", "openrouter":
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
			case "openrouter":
				m, err = bindOpenRouterModel(openrouter.ClientConfig{Connection: connection, BaseURL: "https://content.invalid", HTTPClient: client}, openrouter.ModelConfig{Model: "fake"})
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

func TestAdapterInputContextWindows(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "")
	for _, tc := range []struct {
		name string
		new  func() (model.Model, error)
		want int64
	}{
		{"openai shared", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection()}, openai.ModelConfig{Model: "gpt-5", MaxOutputTokens: 4096})
		}, 272000},
		{"openai dated", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection()}, openai.ModelConfig{Model: "gpt-5-2025-08-07", MaxOutputTokens: 4096})
		}, 272000},
		{"terra with documented input cap", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection()}, openai.ModelConfig{Model: "gpt-6.1-terra", MaxOutputTokens: 6000})
		}, 922000},
		{"openrouter override", func() (model.Model, error) {
			return bindOpenRouterModel(openrouter.ClientConfig{Connection: provider.EnvironmentConnection()}, openrouter.ModelConfig{Model: "openai/gpt-5", InputContextWindowTokens: 12000})
		}, 12000},
		{"custom endpoint unknown", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection(), BaseURL: "https://custom.invalid/v1"}, openai.ModelConfig{Model: "gpt-5"})
		}, 0},
		{"custom endpoint override", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection(), BaseURL: "https://custom.invalid/v1"}, openai.ModelConfig{Model: "gpt-5", InputContextWindowTokens: 12000})
		}, 12000},
		{"output fills shared context", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection()}, openai.ModelConfig{Model: "gpt-5", MaxOutputTokens: 400000})
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := tc.new()
			if err != nil {
				t.Fatal(err)
			}
			if got, err := m.(model.InputContextWindow).InputContextWindow(t.Context()); err != nil || got != tc.want {
				t.Fatalf("input window=%d, error=%v; want %d", got, err, tc.want)
			}
		})
	}
	for _, new := range []func() (model.Model, error){
		func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: provider.EnvironmentConnection()}, openai.ModelConfig{Model: "gpt-5", InputContextWindowTokens: -1})
		},
		func() (model.Model, error) {
			return bindAnthropicModel(anthropic.ClientConfig{Connection: provider.EnvironmentConnection()}, anthropic.ModelConfig{Model: "claude-sonnet-4-6", InputContextWindowTokens: -1})
		},
		func() (model.Model, error) {
			return bindGoogleModel(google.ClientConfig{Connection: provider.EnvironmentConnection()}, google.ModelConfig{Model: "gemini-2.5-flash", InputContextWindowTokens: -1})
		},
		func() (model.Model, error) {
			return bindInceptionModel(inception.ClientConfig{Connection: provider.EnvironmentConnection()}, inception.ModelConfig{Model: "mercury-2", InputContextWindowTokens: -1})
		},
		func() (model.Model, error) {
			return bindOpenRouterModel(openrouter.ClientConfig{Connection: provider.EnvironmentConnection()}, openrouter.ModelConfig{Model: "openai/gpt-5", InputContextWindowTokens: -1})
		},
	} {
		if _, err := new(); err == nil {
			t.Fatal("negative model input metadata accepted")
		}
	}
}

type historyAdapter struct {
	name     string
	newModel func(string, string) (model.Model, error)
	response string
	// foreignReplayErr is the error an adapter returns for replay from another
	// provider, model, or endpoint instead of dropping it; callers must reset.
	// Nil means the adapter drops foreign replay.
	foreignReplayErr error
}

func historyAdapters(t testing.TB) []historyAdapter {
	const args = `{"n":9007199254740993,"decimal":1.2300e+09}`
	responses := map[string]string{
		"openai":     fmt.Sprintf(`{"status":"completed","output":[{"type":"reasoning","encrypted_content":"never-transfer","summary":[{"text":"private-thought"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"visible answer"}],"future":"native-only"},{"type":"function_call","call_id":"unsafe|id","name":"echo","arguments":%q}]}`, args),
		"anthropic":  fmt.Sprintf(`{"stop_reason":"tool_use","content":[{"type":"thinking","thinking":"private-thought","signature":"never-transfer"},{"type":"text","text":"visible answer","future":"native-only"},{"type":"tool_use","id":"unsafe|id","name":"echo","input":%s}]}`, args),
		"google":     fmt.Sprintf(`{"status":"requires_action","steps":[{"type":"thought","signature":"never-transfer","summary":[{"type":"text","text":"private-thought"}]},{"type":"model_output","content":[{"type":"text","text":"visible answer"}],"future":"native-only"},{"type":"function_call","id":"unsafe|id","name":"echo","arguments":%s}]}`, args),
		"inception":  fmt.Sprintf(`{"reasoning_summary":{"content":"private-thought"},"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"visible answer","future":"native-only","tool_calls":[{"id":"unsafe|id","type":"function","function":{"name":"echo","arguments":%q}}]}}]}`, args),
		"openrouter": fmt.Sprintf(`{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"visible answer","future":"native-only","reasoning_details":[{"type":"reasoning.text","text":"private-thought","signature":"never-transfer"}],"tool_calls":[{"id":"unsafe|id","type":"function","function":{"name":"echo","arguments":%q}}]}}]}`, args),
	}
	foreignReplayErrs := map[string]error{"openrouter": openrouter.ErrIncompatibleReplay}
	var adapters []historyAdapter
	for _, adapter := range generationAdapters() {
		adapters = append(adapters, historyAdapter{adapter.name, func(id, url string) (model.Model, error) {
			return adapter.bind(providertest.Connection(t, "test"), url, nil, id)
		}, responses[adapter.name], foreignReplayErrs[adapter.name]})
	}
	return adapters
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
			_, err = replacement.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: history}))
			switch {
			case source.foreignReplayErr != nil:
				if !errors.Is(err, source.foreignReplayErr) {
					t.Fatalf("same-endpoint model change: got %v, want %v", err, source.foreignReplayErr)
				}
			case err != nil:
				t.Fatal(err)
			default:
				if raw := <-sourceRequests; bytes.Contains(raw, []byte("native-only")) {
					t.Fatal("same-endpoint model change reused native replay")
				}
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
					if target.foreignReplayErr != nil {
						// The target endpoint always differs from the source server.
						if !errors.Is(err, target.foreignReplayErr) || len(received) != 0 {
							t.Fatalf("foreign replay: got %v with %d requests, want %v", err, len(received), target.foreignReplayErr)
						}
						return
					}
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
					_, err = sourceModel.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: mixed}))
					if source.foreignReplayErr != nil {
						if !errors.Is(err, source.foreignReplayErr) {
							t.Fatalf("mixed history: got %v, want %v", err, source.foreignReplayErr)
						}
						return
					}
					if err != nil {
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

func TestNativeImageUserAndToolResults(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	im, err := model.NewImage("image/png", encoded.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	for _, vendor := range []string{"openai", "anthropic", "google", "openrouter"} {
		t.Run(vendor, func(t *testing.T) {
			parts := []model.ContentPart{{Text: "before"}, {Image: im}, {Text: "after"}}
			req := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Content: parts}), model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "call", Name: "capture", Arguments: json.RawMessage(`{}`)})}}), model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "capture", Data: json.RawMessage(`{"hidden":"binary-secret"}`), Content: parts, Error: &model.ToolError{Message: "partial-error"}})}})}})
			calls := 0
			client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				calls++
				body, _ := io.ReadAll(r.Body)
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(body, &fields); err != nil {
					t.Fatal(err)
				}
				var wire map[string]any
				if err := json.Unmarshal(body, &wire); err != nil {
					t.Fatal(err)
				}
				var user, output []any
				var callID, resultID string
				asMap := func(v any) map[string]any { return v.(map[string]any) }
				switch vendor {
				case "openai":
					items := wire["input"].([]any)
					user = asMap(items[0])["content"].([]any)
					output = asMap(items[2])["output"].([]any)
					callID = asMap(items[1])["call_id"].(string)
					resultID = asMap(items[2])["call_id"].(string)
				case "anthropic":
					items := wire["messages"].([]any)
					user = asMap(items[0])["content"].([]any)
					call := asMap(asMap(items[1])["content"].([]any)[0])
					result := asMap(asMap(items[2])["content"].([]any)[0])
					callID = call["id"].(string)
					resultID = result["tool_use_id"].(string)
					output = result["content"].([]any)
					if result["is_error"] != true {
						t.Fatal("missing tool error flag")
					}
				case "google":
					items := wire["input"].([]any)
					user = asMap(items[0])["content"].([]any)
					output = asMap(items[2])["result"].([]any)
					callID = asMap(items[1])["id"].(string)
					resultID = asMap(items[2])["call_id"].(string)
					if asMap(items[2])["is_error"] != true || asMap(items[2])["name"] != "capture" {
						t.Fatal("missing tool error/name")
					}
				case "openrouter":
					items := wire["messages"].([]any)
					user = asMap(items[0])["content"].([]any)
					output = asMap(items[2])["content"].([]any)
					callID = asMap(asMap(items[1])["tool_calls"].([]any)[0])["id"].(string)
					resultID = asMap(items[2])["tool_call_id"].(string)
				}
				if callID == "" || resultID != callID {
					t.Fatalf("bad tool correlation %q %q", callID, resultID)
				}
				if len(user) != 3 || len(output) != 4 || asMap(user[0])["text"] != "before" || asMap(user[2])["text"] != "after" || asMap(output[0])["text"] != "before" || asMap(output[2])["text"] != "after" || !strings.Contains(asMap(output[3])["text"].(string), "partial-error") {
					t.Fatalf("bad ordered native blocks user=%v output=%v", user, output)
				}
				b64 := base64.StdEncoding.EncodeToString(encoded.Bytes())
				if strings.Count(string(body), b64) != 2 {
					t.Fatalf("want exactly two native images: %s", body)
				}
				if strings.Contains(string(body), "binary-secret") || !strings.Contains(string(body), "partial-error") {
					t.Fatalf("bad content projection: %s", body)
				}
				expected := map[string]string{"openai": "input_image", "anthropic": "image", "google": "image", "openrouter": "image_url"}[vendor]
				if !strings.Contains(string(body), `"type":"`+expected+`"`) {
					t.Fatalf("missing native image: %s", body)
				}
				reply := `{"status":"completed","output":[],"usage":{}}`
				if vendor == "anthropic" {
					reply = `{"type":"message","role":"assistant","content":[],"stop_reason":"end_turn","usage":{}}`
				}
				if vendor == "google" {
					reply = `{"status":"completed","steps":[],"usage":{}}`
				}
				if vendor == "openrouter" {
					reply = `{"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`
				}
				if strings.Contains(r.URL.Path, "input_tokens") || strings.Contains(r.URL.Path, "count_tokens") {
					reply = `{"input_tokens":17}`
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply)), Request: r}, nil
			})}
			t.Setenv("ZENLOOP_IMAGE_KEY", "fixture")
			connection := provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_IMAGE_KEY"}}
			var m model.Model
			var err error
			switch vendor {
			case "openai":
				m, err = bindOpenAIModel(openai.ClientConfig{Connection: connection, BaseURL: "https://image.invalid", HTTPClient: client}, openai.ModelConfig{Model: "test"})
			case "anthropic":
				m, err = bindAnthropicModel(anthropic.ClientConfig{Connection: connection, BaseURL: "https://image.invalid", HTTPClient: client}, anthropic.ModelConfig{Model: "test"})
			case "google":
				m, err = bindGoogleModel(google.ClientConfig{Connection: connection, BaseURL: "https://image.invalid", HTTPClient: client}, google.ModelConfig{Model: "test"})
			case "openrouter":
				m, err = bindOpenRouterModel(openrouter.ClientConfig{Connection: connection, BaseURL: "https://image.invalid", HTTPClient: client}, openrouter.ModelConfig{Model: "test"})
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = m.Generate(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			wantCalls := 1
			if vendor == "openai" || vendor == "anthropic" {
				counter := m.(model.InputTokenCounter)
				count, err := counter.CountInputTokens(t.Context(), req)
				if err != nil || !count.Known || count.Tokens != 17 {
					t.Fatalf("count=%+v err=%v", count, err)
				}
				wantCalls = 2
			}
			invalid := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.Assistant, Content: []model.ContentPart{{Image: im}}})}})
			if _, err = m.Generate(t.Context(), invalid); err == nil || !strings.Contains(err.Error(), "unsupported") {
				t.Fatalf("assistant image silently accepted: %v", err)
			}
			if calls != wantCalls {
				t.Fatalf("calls=%d", calls)
			}
		})
	}
}

func TestExplicitContextResetPreservesVisibleToolExchange(t *testing.T) {
	for _, adapter := range historyAdapters(t) {
		t.Run(adapter.name, func(t *testing.T) {
			received := make(chan []byte, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				received <- body
				fmt.Fprint(w, adapter.response)
			}))
			defer server.Close()
			client, err := adapter.newModel("configured", server.URL)
			if err != nil {
				t.Fatal(err)
			}
			response, err := client.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "old context"})}}))
			if err != nil {
				t.Fatal(err)
			}
			<-received
			{
				input := response.Message.Input()
				call := input.ToolCalls[0]
				input.ToolCalls[0] = call.WithIdentity("echo-calm-blue-otter-1", call.ID())
				response.Message = model.NewMessage(input)
			}
			history := []model.Message{response.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "echo-calm-blue-otter-1", Name: "echo", Data: []byte(`{"text":"result"}`)})}})}
			before := slices.Clone(history)
			reset, err := client.(model.ContextResetter).ResetContext(t.Context(), history)
			if adapter.name == "google" {
				if err == nil {
					t.Fatal("discarded required native thoughts")
				}
				if !reflect.DeepEqual(before, history) {
					t.Fatal("failed reset mutated replay")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, history) || reset[0].ToolCalls().At(0).ID() != before[0].ToolCalls().At(0).ID() || !reflect.DeepEqual(reset[1].ToolResults(), before[1].ToolResults()) {
				t.Fatal("reset damaged original or tool relationships")
			}
			messages := append([]model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "new checkpoint"})}, reset...)
			if _, err := client.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: messages})); err != nil {
				t.Fatal(err)
			}
			wire := <-received
			assertEnvelopeIDs(t, wire, "echo-calm-blue-otter-1")
			if call, result := portableIDs(t, wire, adapter.name); call == "" || call != result {
				t.Fatalf("reset broke correlation: %q %q", call, result)
			}
			if !bytes.Contains(wire, []byte("visible answer")) || !bytes.Contains(wire, []byte("result")) || !bytes.Contains(wire, []byte("9007199254740993")) || bytes.Contains(wire, []byte("never-transfer")) || bytes.Contains(wire, []byte("private-thought")) {
				t.Fatalf("unsafe reset request: %s", wire)
			}
			if _, err := client.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: append([]model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "old context"})}, history...)})); err != nil {
				t.Fatal(err)
			}
			original := <-received
			if adapter.name != "inception" && !bytes.Contains(original, []byte("never-transfer")) {
				t.Fatal("reset mutated original native replay")
			}
		})
	}
}

var responseVendors = []string{"openai", "anthropic", "google", "inception", "openrouter"}

// chatCompletions reports vendors whose response is one Chat Completions choice
// replayed as a single assistant message block.
func chatCompletions(vendor string) bool { return vendor == "inception" || vendor == "openrouter" }

type payloadResponse struct {
	body, key, value, text string
	blocks                 []string
}

func responsePayload(vendor, mode string, size int) payloadResponse {
	text := "done"
	payload := strings.Repeat("x", size)
	if mode == "visible" {
		text = strings.Repeat("source\n\t\"日本語\\", size/len("source\n\t\"日本語\\"))
	}
	count := 1
	if mode == "many" {
		count = 128
		payload = strings.Repeat("x", size/count)
	}
	if mode == "ignored" || mode == "visible" {
		payload = ""
	}
	quote := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	blocks := make([]string, 0, count+1)
	key, suffix := "output", `,"status":"completed","usage":{"input_tokens":17,"output_tokens":3}}`
	var block string
	switch vendor {
	case "openai":
		block = `{ "type":"reasoning", "summary":[], "encrypted_content":` + quote(payload) + `, "future":1.2300e+09 }`
		for i := range count {
			blocks = append(blocks, strings.TrimSuffix(block, " }")+fmt.Sprintf(`, "index":%d }`, i))
		}
		blocks = append(blocks, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":`+quote(text)+`}]}`)
	case "anthropic":
		key, suffix = "content", `,"stop_reason":"end_turn","usage":{"input_tokens":17,"output_tokens":3}}`
		block = `{ "type":"redacted_thinking", "data":` + quote(payload) + `, "future":1.2300e+09 }`
		for i := range count {
			blocks = append(blocks, strings.TrimSuffix(block, " }")+fmt.Sprintf(`, "index":%d }`, i))
		}
		blocks = append(blocks, `{"type":"text","text":`+quote(text)+`}`)
	case "google":
		key, suffix = "steps", `,"status":"completed","usage":{"total_input_tokens":17,"total_output_tokens":3}}`
		block = `{ "type":"thought", "summary":[], "signature":` + quote(payload) + `, "future":1.2300e+09 }`
		for i := range count {
			blocks = append(blocks, strings.TrimSuffix(block, " }")+fmt.Sprintf(`, "index":%d }`, i))
		}
		blocks = append(blocks, `{"type":"model_output","content":[{"type":"text","text":`+quote(text)+`}]}`)
	case "inception", "openrouter":
		key, suffix = "choices", `,"usage":{"prompt_tokens":17,"completion_tokens":3}}`
		chunks := make([]string, count)
		for i := range chunks {
			chunks[i] = quote(fmt.Sprintf("%d:", i) + payload)
		}
		blocks = append(blocks, `{ "role":"assistant", "content":`+quote(text)+`, "future":[`+strings.Join(chunks, ",")+`], "number":1.2300e+09 }`)
	}
	value := "[" + strings.Join(blocks, ",") + "]"
	if chatCompletions(vendor) {
		value = `[{"index":0,"message":` + blocks[0] + `,"finish_reason":"stop"}]`
	}
	body := `{"id":"response","model":"reported","` + key + `":` + value + suffix
	if mode == "ignored" {
		body = body[:len(body)-1] + `,"ignored":` + quote(strings.Repeat("x", size)) + `}`
	}
	return payloadResponse{body: body, key: key, value: value, text: text, blocks: blocks}
}

func payloadModel(tb testing.TB, vendor string, transport providertest.RoundTripper) model.Model {
	tb.Helper()
	connection := provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_RESPONSE_PAYLOAD_KEY"}}
	m, err := generationAdapterNamed(tb, vendor).bind(connection, "https://response.invalid", &http.Client{Transport: transport}, "fake")
	if err != nil {
		tb.Fatal(err)
	}
	return m
}

func payloadReply(r *http.Request, body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: make(http.Header), ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

func TestResponseEnvelopeSemantics(t *testing.T) {
	t.Setenv("ZENLOOP_RESPONSE_PAYLOAD_KEY", "test")
	for _, vendor := range responseVendors {
		t.Run(vendor, func(t *testing.T) {
			f := responsePayload(vendor, "opaque", 32)
			for _, tc := range []struct {
				name, body string
				fail       bool
				blocks     int
			}{
				{"exact-case", f.body[:len(f.body)-1] + `,"` + strings.ToUpper(f.key) + `":null,"ID":"wrong"}`, false, len(f.blocks)},
				{"replaced-invalid-array", `{"` + f.key + `":false,` + f.body[1:], false, len(f.blocks)},
				{"replaced-array", `{"` + f.key + `":[{"bad":true}],` + f.body[1:], false, len(f.blocks)},
				{"final-null", f.body[:len(f.body)-1] + `,"` + f.key + `":null}`, chatCompletions(vendor), 0},
				{"final-invalid", f.body[:len(f.body)-1] + `,"` + f.key + `":false}`, true, 0},
				{"replaced-metadata", f.body[:len(f.body)-1] + `,"usage":{"output_tokens":3,"completion_tokens":3,"total_output_tokens":3},"reasoning":{"context":"old"},"reasoning":{}}`, false, len(f.blocks)},
				{"optional-malformed", f.body[:len(f.body)-1] + `,"id":false,"model":{},"service_tier":[],"usage":true}`, false, len(f.blocks)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					m := payloadModel(t, vendor, func(r *http.Request) (*http.Response, error) {
						defer r.Body.Close()
						_, err := io.Copy(io.Discard, r.Body)
						return payloadReply(r, tc.body), err
					})
					out, err := m.Generate(t.Context(), model.Request{})
					if (err != nil) != tc.fail {
						t.Fatalf("failure=%v: %v", tc.fail, err)
					}
					if !tc.fail && out.Message.Replay().Blocks().Len() != tc.blocks {
						t.Fatalf("replay count=%d want %d", out.Message.Replay().Blocks().Len(), tc.blocks)
					}
					if tc.name == "replaced-metadata" && (out.InputTokenCount != nil || vendor == "openai" && out.Metadata.ReasoningContext != "") {
						t.Fatalf("metadata merged instead of replaced: %+v", out)
					}
					if tc.name == "optional-malformed" && (out.Metadata.ResponseID != "" || out.Metadata.Model != "" || out.Metadata.ServiceTier != "" || out.InputTokenCount != nil || out.Usage.InputTokens != 0 || out.Usage.OutputTokens != 0) {
						t.Fatalf("malformed metadata was retained: %+v", out)
					}
					if tc.name == "exact-case" && out.Metadata.ResponseID != "response" {
						t.Fatalf("case changed metadata: %+v", out.Metadata)
					}
				})
			}
		})
	}
}

func TestResponsePayloadReplay(t *testing.T) {
	t.Setenv("ZENLOOP_RESPONSE_PAYLOAD_KEY", "test")
	for _, vendor := range responseVendors {
		t.Run(vendor, func(t *testing.T) {
			f := responsePayload(vendor, "many", 4096)
			calls := 0
			m := payloadModel(t, vendor, func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				calls++
				if calls == 2 {
					remaining := raw
					for _, block := range f.blocks {
						offset := bytes.Index(remaining, []byte(block))
						if offset < 0 {
							return nil, fmt.Errorf("native lexical bytes changed")
						}
						remaining = remaining[offset+len(block):]
					}
				}
				if calls > 2 {
					return nil, fmt.Errorf("unexpected call")
				}
				return payloadReply(r, f.body), nil
			})
			out, err := m.Generate(t.Context(), model.Request{})
			if err != nil {
				t.Fatal(err)
			}
			if out.Message.Text() != f.text || out.InputTokenCount == nil || out.InputTokenCount.Tokens != 17 {
				t.Fatalf("projection/count mismatch: %+v", out)
			}
			if out.Message.Replay().Blocks().Len() != len(f.blocks) {
				t.Fatal("native block count changed")
			}
			for i, block := range out.Message.Replay().Blocks().All() {
				if block.String() != f.blocks[i] {
					t.Fatalf("native block %d changed", i)
				}
			}
			if _, err = m.Generate(t.Context(), model.NewRequest(model.RequestInput{Messages: []model.Message{out.Message}})); err != nil {
				t.Fatal(err)
			}
			if calls != 2 {
				t.Fatalf("calls=%d", calls)
			}
		})
	}
}

var responsePayloadSink model.Response

func BenchmarkResponsePayload(b *testing.B) {
	b.Setenv("ZENLOOP_RESPONSE_PAYLOAD_KEY", "test")
	for _, vendor := range responseVendors {
		for _, mode := range []string{"opaque", "visible", "many", "ignored"} {
			for _, mib := range []int{0, 1, 8} {
				if mib == 0 && mode != "opaque" {
					continue
				}
				b.Run(fmt.Sprintf("%s/%s/MiB=%d", vendor, mode, mib), func(b *testing.B) {
					f := responsePayload(vendor, mode, mib<<20)
					m := payloadModel(b, vendor, func(r *http.Request) (*http.Response, error) {
						defer r.Body.Close()
						_, err := io.Copy(io.Discard, r.Body)
						return payloadReply(r, f.body), err
					})
					req := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "inspect"})}})
					out, err := m.Generate(b.Context(), req)
					if err != nil || out.Message.Text() != f.text || out.StopReason != model.Complete {
						b.Fatalf("fixture: %v", err)
					}
					b.ReportAllocs()
					b.SetBytes(int64(len(f.body)))
					for b.Loop() {
						responsePayloadSink, err = m.Generate(b.Context(), req)
						if err != nil {
							b.Fatal(err)
						}
					}
					responsePayloadSink = model.Response{}
				})
			}
		}
	}
}

// BenchmarkResponseRetainedMemory reports the heap a returned response keeps
// once its model, transport and source are gone, as two-GC live checkpoints.
// Run one case per process with -benchtime 1x.
func BenchmarkResponseRetainedMemory(b *testing.B) {
	b.Setenv("ZENLOOP_RESPONSE_PAYLOAD_KEY", "test")
	for _, vendor := range responseVendors {
		for _, mode := range []string{"opaque", "visible", "many", "ignored"} {
			for _, mib := range []int{1, 8} {
				b.Run(fmt.Sprintf("%s/%s/MiB=%d", vendor, mode, mib), func(b *testing.B) {
					var retained int64
					for b.Loop() {
						retained = retainedResponseHeap(b, vendor, mode, mib<<20)
					}
					b.ReportMetric(float64(retained), "retained-B")
				})
			}
		}
	}
}

func retainedResponseHeap(b *testing.B, vendor, mode string, size int) int64 {
	generate := func(size int) model.Response {
		f := responsePayload(vendor, mode, size)
		m := payloadModel(b, vendor, func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			_, err := io.Copy(io.Discard, r.Body)
			return payloadReply(r, f.body), err
		})
		out, err := m.Generate(context.Background(), model.Request{})
		if err != nil {
			b.Fatal(err)
		}
		return out
	}
	_ = generate(0)
	runtime.GC()
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	out := generate(size)
	runtime.GC()
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if out.StopReason != model.Complete {
		b.Fatal("unexpected response")
	}
	runtime.KeepAlive(out)
	return int64(after.HeapAlloc) - int64(before.HeapAlloc)
}

func TestMalformedResponseProjectionRetainsCompleteReplay(t *testing.T) {
	t.Setenv("ZENLOOP_RESPONSE_PAYLOAD_KEY", "test")
	for _, vendor := range responseVendors {
		t.Run(vendor, func(t *testing.T) {
			f := responsePayload(vendor, "many", 1024)
			invalid := 2
			if chatCompletions(vendor) {
				invalid = 0
			}
			replacement := `{"type":false}`
			if chatCompletions(vendor) {
				replacement = `{"role":false}`
			}
			f.body = strings.Replace(f.body, f.blocks[invalid], replacement, 1)
			f.blocks[invalid] = replacement
			m := payloadModel(t, vendor, func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				_, err := io.Copy(io.Discard, r.Body)
				return payloadReply(r, f.body), err
			})
			out, err := m.Generate(t.Context(), model.Request{})
			if err == nil {
				t.Fatal("invalid typed projection accepted")
			}
			if out.Message.Replay().Blocks().Len() != len(f.blocks) {
				t.Fatalf("replay lost after projection failure: %d", out.Message.Replay().Blocks().Len())
			}
			for i, block := range out.Message.Replay().Blocks().All() {
				if block.String() != f.blocks[i] {
					t.Fatalf("block %d changed after projection failure", i)
				}
			}
		})
	}
}

func TestAdaptersShareMixedPreparedHistory(t *testing.T) {
	t.Setenv("ZENLOOP_SHARED_ADAPTER_KEY", "test")
	for _, vendor := range []string{"openai", "anthropic", "google", "inception", "openrouter"} {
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
			case "inception", "openrouter":
				native = ` { "role":"assistant", "content":null, "tool_calls":[{"id":"wire-call","type":"function","function":{"name":"echo","arguments":"{}"}}], "future":1.2300e+09 } `
			}
			connection := provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_SHARED_ADAPTER_KEY"}}
			var expectedEnvelope string
			calls := 0
			client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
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
				case "inception", "openrouter":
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
			case "openrouter":
				m, err = bindOpenRouterModel(openrouter.ClientConfig{Connection: connection, BaseURL: endpoint, HTTPClient: client}, openrouter.ModelConfig{Model: "fake"})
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

func TestBoundModelLoadsAndReusesInputLimits(t *testing.T) {
	temporary := errors.New("temporary catalog failure")
	calls := 0
	client, err := google.NewClient(google.ClientConfig{
		BaseURL:    "https://generativelanguage.googleapis.com",
		Connection: providertest.Connection(t, "fixture"),
		HTTPClient: &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.Method != http.MethodGet || r.URL.Path != "/v1beta/models/gemini-fixture" {
				t.Errorf("unexpected metadata request %s %s", r.Method, r.URL.Path)
			}
			if calls == 1 {
				return nil, temporary
			}
			return providertest.JSONResponse(r, http.StatusOK, `{"name":"models/gemini-fixture","inputTokenLimit":9000,"outputTokenLimit":3000}`), nil
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	models, err := model.NewClientSet(map[string]model.Client{"gemini": client})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := models.SelectModel("gemini", google.ModelConfig{Model: "gemini-fixture", MaxOutputTokens: 1000})
	if err != nil || calls != 0 {
		t.Fatalf("binding made %d requests and returned %v", calls, err)
	}
	window := bound.(model.InputContextWindow)
	if _, err := window.InputContextWindow(t.Context()); !errors.Is(err, temporary) {
		t.Fatalf("expected lookup failure, got %v", err)
	}
	for range 2 {
		if got, err := window.InputContextWindow(t.Context()); got != 9000 || err != nil {
			t.Fatalf("budget = %d, error = %v", got, err)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := window.InputContextWindow(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected one failed request and one successful request, got %d", calls)
	}
}
