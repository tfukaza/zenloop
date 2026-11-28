package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func pointer[T any](v T) *T { return &v }
func decodeJSON(raw []byte) (any, error) {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	err := decoder.Decode(&value)
	return value, err
}

func TestLosslessReasoningAcrossToolRounds(t *testing.T) {
	for _, a := range adapters(t) {
		t.Run(a.name, func(t *testing.T) {
			var first map[string]json.RawMessage
			if err := json.Unmarshal([]byte(a.initial), &first); err != nil {
				t.Fatal(err)
			}
			key := "output"
			if a.name == "anthropic" {
				key = "content"
			}
			if a.name == "google" {
				key = "steps"
			}
			var native []map[string]any
			if err := json.Unmarshal(first[key], &native); err != nil {
				t.Fatal(err)
			}
			native[0]["future_nested"] = map[string]any{"blank": "", "array": []any{}, "number": 1234567890123456789}
			switch a.name {
			case "openai":
				native[0]["summary"] = []any{map[string]any{"type": "summary_text", "text": "debug summary"}}
			case "anthropic":
				native[0]["thinking"] = "" // Empty thinking must survive with its signature.
			case "google":
				native[0]["summary"] = []any{map[string]any{"type": "text", "text": "debug summary", "future": "kept"}}
			}
			if a.name == "google" {
				native[1]["arguments"] = map[string]any{"number": int64(9007199254740993)}
			}
			replies := make([]string, 2)
			nativeTurns := make([][]any, 2)
			for turn := range 2 {
				opaqueField := "signature"
				if a.name == "openai" {
					opaqueField = "encrypted_content"
				}
				native[0][opaqueField] = fmt.Sprintf("opaque-turn-%d", turn+1)
				encoded, err := json.Marshal(native)
				if err != nil {
					t.Fatal(err)
				}
				decoded, err := decodeJSON(encoded)
				if err != nil {
					t.Fatal(err)
				}
				nativeTurns[turn] = decoded.([]any)
				first[key] = encoded
				reply, err := json.Marshal(first)
				if err != nil {
					t.Fatal(err)
				}
				replies[turn] = string(reply)
			}
			resultJSON := map[string]string{
				"openai":    `[{"type":"function_call_output","call_id":"call_1","output":"{\"call_id\":\"call_1\",\"data\":{\"text\":\"hello\"},\"error\":null}"},{"type":"function_call_output","call_id":"call_2","output":"{\"call_id\":\"call_2\",\"data\":{\"text\":\"error\"},\"error\":{\"message\":\"tool failed\"}}"}]`,
				"anthropic": `[{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":[{"type":"text","text":"{\"call_id\":\"call_1\",\"data\":{\"text\":\"hello\"},\"error\":null}"}],"is_error":false},{"type":"tool_result","tool_use_id":"call_2","content":[{"type":"text","text":"{\"call_id\":\"call_2\",\"data\":{\"text\":\"error\"},\"error\":{\"message\":\"tool failed\"}}"}],"is_error":true}]}]`,
				"google":    `[{"type":"function_result","call_id":"call_1","name":"echo","is_error":false,"result":[{"type":"text","text":"{\"call_id\":\"call_1\",\"data\":{\"text\":\"hello\"},\"error\":null}"}]},{"type":"function_result","call_id":"call_2","name":"missing","is_error":true,"result":[{"type":"text","text":"{\"call_id\":\"call_2\",\"data\":{\"text\":\"error\"},\"error\":{\"message\":\"tool failed\"}}"}]}]`,
			}[a.name]
			decodedResults, err := decodeJSON([]byte(resultJSON))
			if err != nil {
				t.Fatal(err)
			}
			results := decodedResults.([]any)
			prefixes := make([][]any, 3)
			for turn, native := range nativeTurns {
				prefix := append([]any(nil), prefixes[turn]...)
				if a.name == "anthropic" {
					prefix = append(prefix, map[string]any{"role": "assistant", "content": native})
				} else {
					prefix = append(prefix, native...)
				}
				prefixes[turn+1] = append(prefix, results...)
			}
			var round int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				round++
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					http.Error(w, "invalid request JSON", http.StatusBadRequest)
					return
				}
				if round > 1 {
					field := "input"
					if a.name == "anthropic" {
						field = "messages"
					}
					decoded, err := decodeJSON(body[field])
					input, ok := decoded.([]any)
					want := prefixes[min(round-1, 2)]
					if err != nil || !ok || len(input) < 1+len(want) {
						t.Errorf("round %d missing replay input: %s, %v", round, body[field], err)
					} else if !reflect.DeepEqual(input[1:1+len(want)], want) {
						t.Errorf("round %d changed native turns or tool results: %s", round, body[field])
					}
				}
				w.Header().Set("Content-Type", "application/json")
				if round <= 2 {
					fmt.Fprint(w, replies[round-1])
				} else {
					fmt.Fprint(w, a.complete("done"))
				}
			}))
			defer server.Close()
			m, err := a.new(server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			history := []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "hello"})}
			for n := 0; n < 4; n++ {
				out, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{Messages: history}))
				if err != nil {
					t.Fatal(err)
				}
				if n < 2 && a.name != "anthropic" && (out.Message.Reasoning().Len() != 1 || out.Message.Reasoning().At(0) != "debug summary") {
					t.Fatalf("summary: %+v", out.Message)
				}
				if n < 2 && a.name == "google" && !strings.Contains(out.Message.ToolCalls().At(0).Arguments().String(), "9007199254740993") {
					t.Fatal("tool argument precision lost")
				}
				if n < 2 && out.Message.Text() != "" {
					t.Fatal("reasoning leaked into response text")
				}
				history = append(history, out.Message)
				if n < 2 {
					history = append(history, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call_1", Name: "echo", Data: json.RawMessage("{\"text\":\"hello\"}")}), model.NewToolResult(model.ToolResultInput{CallID: "call_2", Name: "missing", Data: json.RawMessage("{\"text\":\"error\"}"), Error: &model.ToolError{Message: "tool failed"}})}}))
				} else {
					history = append(history, model.NewMessage(model.MessageInput{Role: model.User, Text: "follow-up"}))
				}
			}
		})
	}
}

func TestProviderOptionsAreFrozenAndMapped(t *testing.T) {
	for _, a := range adapters(t) {
		t.Run(a.name, func(t *testing.T) {
			var expected string
			var construct func(string, *http.Client) (model.Model, error)
			var mutate func()
			schema := map[string]any{"type": "object", "properties": map[string]any{}}
			extra := map[string]json.RawMessage{"future": json.RawMessage(`{"enabled":true}`)}
			switch a.name {
			case "openai":
				options := openai.Options{Reasoning: &openai.ReasoningOptions{Summary: "auto", Context: "all_turns"}, Text: &openai.TextOptions{Verbosity: "low", Format: &openai.TextFormat{Type: "json_schema", Name: "answer", Schema: schema, Strict: pointer(true)}}, Temperature: pointer(0.0), TopP: pointer(0.5), ParallelToolCalls: pointer(false), ToolChoice: &openai.ToolChoice{Type: "auto"}, StrictTools: pointer(true), ServiceTier: "flex", PromptCacheKey: "cache", PromptCacheOptions: &openai.PromptCacheOptions{Mode: "implicit", TTL: "30m"}, PromptCacheRetention: "24h", ExtraBody: extra}
				construct = func(base string, c *http.Client) (model.Model, error) {
					return bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "test-key"), BaseURL: base + "/v1", HTTPClient: c}, openai.ModelConfig{ReasoningEffort: "high", Model: "fake", Options: options})
				}
				mutate = func() {
					options.Reasoning.Summary = "changed"
					*options.ParallelToolCalls = true
					*options.Temperature = 1
				}
				expected = `{"reasoning":{"effort":"high","summary":"auto","context":"all_turns"},"text":{"verbosity":"low","format":{"type":"json_schema","name":"answer","strict":true,"schema":{"type":"object","properties":{}}}},"temperature":0,"top_p":0.5,"parallel_tool_calls":false,"tool_choice":"auto","service_tier":"flex","prompt_cache_key":"cache","prompt_cache_options":{"mode":"implicit","ttl":"30m"},"prompt_cache_retention":"24h","future":{"enabled":true}}`
			case "anthropic":
				options := anthropic.Options{Thinking: &anthropic.ThinkingOptions{Type: "adaptive", Display: "updates", BlockBinding: &anthropic.BlockBinding{PrefixMismatchBehavior: "error"}}, OutputConfig: &anthropic.OutputOptions{Format: &anthropic.JSONFormat{Type: "json_schema", Schema: schema}}, ToolChoice: &anthropic.ToolChoice{Type: "auto", DisableParallelToolUse: pointer(false)}, Temperature: pointer(0.0), TopP: pointer(0.5), TopK: pointer(int64(0)), StopSequences: []string{"STOP"}, ServiceTier: "standard_only", CacheControl: &anthropic.CacheOptions{Type: "ephemeral", TTL: "1h"}, StrictTools: pointer(true), Betas: []string{"caller-beta"}, ExtraBody: extra}
				construct = func(base string, c *http.Client) (model.Model, error) {
					return bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(t, "test-key"), BaseURL: base, HTTPClient: c}, anthropic.ModelConfig{Effort: "high", Model: "fake", Options: options})
				}
				mutate = func() {
					options.Thinking.Display = "omitted"
					options.StopSequences[0] = "CHANGED"
					options.Betas[0] = "CHANGED"
				}
				expected = `{"thinking":{"type":"adaptive","display":"updates","block_binding":{"prefix_mismatch_behavior":"error"}},"output_config":{"effort":"high","format":{"type":"json_schema","schema":{"type":"object","properties":{}}}},"tool_choice":{"type":"auto","disable_parallel_tool_use":false},"temperature":0,"top_p":0.5,"top_k":0,"stop_sequences":["STOP"],"service_tier":"standard_only","cache_control":{"type":"ephemeral","ttl":"1h"},"future":{"enabled":true}}`
			case "google":
				options := google.Options{ThinkingSummaries: "none", Seed: pointer(0), StopSequences: []string{"STOP"}, ToolChoice: &google.ToolChoice{Mode: "auto", AllowedFunctions: []string{"echo"}}, ResponseFormat: &google.TextFormat{Type: "text", MIMEType: "application/json", Schema: schema}, ServiceTier: "flex", ExtraBody: extra}
				construct = func(base string, c *http.Client) (model.Model, error) {
					return bindGoogleModel(google.ClientConfig{Connection: testConnection(t, "test-key"), BaseURL: base, HTTPClient: c}, google.ModelConfig{ThinkingLevel: "high", Model: "fake", Options: options})
				}
				mutate = func() {
					*options.Seed = 99
					options.StopSequences[0] = "CHANGED"
					options.ToolChoice.AllowedFunctions[0] = "CHANGED"
				}
				expected = `{"generation_config":{"thinking_level":"high","thinking_summaries":"none","seed":0,"stop_sequences":["STOP"],"tool_choice":{"allowed_tools":{"mode":"auto","tools":["echo"]}}},"response_format":{"type":"text","mime_type":"application/json","schema":{"type":"object","properties":{}}},"service_tier":"flex","future":{"enabled":true}}`
			}
			decoded, err := decodeJSON([]byte(expected))
			if err != nil {
				t.Fatal(err)
			}
			want := decoded.(map[string]any)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				decoder := json.NewDecoder(r.Body)
				decoder.UseNumber()
				if err := decoder.Decode(&body); err != nil {
					t.Error(err)
					http.Error(w, "invalid request JSON", http.StatusBadRequest)
					return
				}
				for k, v := range want {
					got := body[k]
					if k == "generation_config" {
						g := got.(map[string]any)
						if g["max_output_tokens"] != json.Number("4096") {
							t.Error("output limit overwritten")
						}
						delete(g, "max_output_tokens")
					}
					if !reflect.DeepEqual(got, v) {
						t.Errorf("%s: got %+v want %+v", k, got, v)
					}
				}
				if a.name == "anthropic" && r.Header.Get("anthropic-beta") != "caller-beta,thinking-display-updates-2026-08-18,thinking-binding-controls-2026-08-01" {
					t.Errorf("beta header: %q", r.Header.Get("anthropic-beta"))
				}
				if a.name != "google" {
					tools := body["tools"].([]any)
					if tools[0].(map[string]any)["strict"] != true {
						t.Error("strict tool option lost")
					}
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, a.complete("done"))
			}))
			defer server.Close()
			m, err := construct(server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			mutate()
			schema["type"] = "array"
			extra["future"][0] = '['
			definition, err := model.NewToolDefinition(model.ToolDefinitionInput{Name: "echo", Parameters: map[string]any{"type": "object"}})
			if err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			for n := 0; n < 4; n++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "hello"})}, Tools: []model.ToolDefinition{definition}}))
					if err != nil {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
		})
	}
}

func TestInvalidProviderOptions(t *testing.T) {
	for _, tc := range []struct {
		name string
		new  func() (model.Model, error)
	}{
		{"openai reserved", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "key")}, openai.ModelConfig{Model: "fake", Options: openai.Options{ExtraBody: map[string]json.RawMessage{"input": json.RawMessage(`[]`)}}})
		}},
		{"openai conflict", func() (model.Model, error) {
			return bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "key")}, openai.ModelConfig{Model: "fake", Options: openai.Options{Reasoning: &openai.ReasoningOptions{}, ExtraBody: map[string]json.RawMessage{"reasoning": json.RawMessage(`{"effort":"low"}`)}}, ReasoningEffort: "high"})
		}},
		{"manual no budget", func() (model.Model, error) {
			return bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(t, "key")}, anthropic.ModelConfig{Model: "fake", Options: anthropic.Options{Thinking: &anthropic.ThinkingOptions{Type: "enabled"}}})
		}},
		{"manual forced tool", func() (model.Model, error) {
			return bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(t, "key")}, anthropic.ModelConfig{Model: "fake", Options: anthropic.Options{Thinking: &anthropic.ThinkingOptions{Type: "enabled", BudgetTokens: pointer(int64(1024))}, ToolChoice: &anthropic.ToolChoice{Type: "any"}}})
		}},
		{"disabled display", func() (model.Model, error) {
			return bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(t, "key")}, anthropic.ModelConfig{Model: "fake", Options: anthropic.Options{Thinking: &anthropic.ThinkingOptions{Type: "disabled", Display: "summarized"}}})
		}},
		{"adaptive budget", func() (model.Model, error) {
			return bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(t, "key")}, anthropic.ModelConfig{Model: "fake", Options: anthropic.Options{Thinking: &anthropic.ThinkingOptions{Type: "adaptive", BudgetTokens: pointer(int64(1024))}}})
		}},
		{"extension thinking contradiction", func() (model.Model, error) {
			return bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(t, "key")}, anthropic.ModelConfig{Model: "fake", Options: anthropic.Options{Thinking: &anthropic.ThinkingOptions{Type: "disabled"}, ExtraBody: map[string]json.RawMessage{"thinking": json.RawMessage(`{"display":"summarized"}`)}}})
		}},
		{"gemini reserved", func() (model.Model, error) {
			return bindGoogleModel(google.ClientConfig{Connection: testConnection(t, "key")}, google.ModelConfig{Model: "fake", Options: google.Options{ExtraBody: map[string]json.RawMessage{"generation_config": json.RawMessage(`{"max_output_tokens":1}`)}}})
		}},
		{"gemini null generation", func() (model.Model, error) {
			return bindGoogleModel(google.ClientConfig{Connection: testConnection(t, "key")}, google.ModelConfig{Model: "fake", Options: google.Options{ExtraBody: map[string]json.RawMessage{"generation_config": json.RawMessage(`null`)}}})
		}},
		{"gemini wrong API", func() (model.Model, error) {
			return bindGoogleModel(google.ClientConfig{Connection: testConnection(t, "key")}, google.ModelConfig{Model: "fake", Options: google.Options{ExtraBody: map[string]json.RawMessage{"generation_config": json.RawMessage(`{"thinking_budget":1024}`)}}})
		}},
		{"gemini explicit cache", func() (model.Model, error) {
			return bindGoogleModel(google.ClientConfig{Connection: testConnection(t, "key")}, google.ModelConfig{Model: "fake", Options: google.Options{ExtraBody: map[string]json.RawMessage{"cached_content": json.RawMessage(`"cached"`)}}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.new(); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}

func TestUnsupportedNativeResponsesRemainInspectable(t *testing.T) {
	for _, a := range adapters(t) {
		t.Run(a.name, func(t *testing.T) {
			var obj map[string]json.RawMessage
			_ = json.Unmarshal([]byte(a.initial), &obj)
			key := "output"
			if a.name == "anthropic" {
				key = "content"
			}
			if a.name == "google" {
				key = "steps"
			}
			var blocks []json.RawMessage
			_ = json.Unmarshal(obj[key], &blocks)
			blocks = append(blocks, json.RawMessage(`{"type":"future_action","secret":"native-state"}`))
			obj[key], _ = json.Marshal(blocks)
			reply, _ := json.Marshal(obj)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, string(reply))
			}))
			defer server.Close()
			m, err := a.new(server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			out, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "hello"})}}))
			if err == nil || out.Message.Replay().Empty() || out.Metadata.ResponseID == "" {
				t.Fatalf("native diagnostic reply lost: %+v %v", out, err)
			}
		})
	}
}
