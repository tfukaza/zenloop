package integration_test

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type adapter struct {
	name, path, authHeader, authValue, resultType string
	new                                           func(string, *http.Client) (model.Model, error)
	initial                                       string
	complete                                      func(string) string
	incomplete                                    string
}

func adapters(t testing.TB) []adapter {
	return []adapter{
		{
			name: "openai", path: "/v1/responses", authHeader: "Authorization", authValue: "Bearer test-key", resultType: "function_call_output",
			new: func(base string, c *http.Client) (model.Model, error) {
				return bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "test-key"), BaseURL: base + "/v1", HTTPClient: c}, openai.ModelConfig{Model: "fake", MaxOutputTokens: 123})
			},
			initial: `{"id":"resp_1","object":"response","model":"fake","status":"completed","output":[{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"opaque","future_field":"retained"},{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_1","name":"echo","arguments":"{\"value\":\"hello\"}"},{"id":"fc_2","type":"function_call","status":"completed","call_id":"call_2","name":"missing","arguments":"{}"}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`,
			complete: func(text string) string {
				return fmt.Sprintf(`{"id":"resp_final","object":"response","model":"fake","status":"completed","output":[{"id":"msg_final","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":%q,"annotations":[]}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`, text)
			},
			incomplete: `{"id":"resp_short","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"function_call","call_id":"danger","name":"echo","arguments":"{}","status":"incomplete"}]}`,
		},
		{
			name: "anthropic", path: "/v1/messages", authHeader: "Authorization", authValue: "Bearer test-key", resultType: "tool_result",
			new: func(base string, c *http.Client) (model.Model, error) {
				return bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(t, "test-key"), BaseURL: base, HTTPClient: c}, anthropic.ModelConfig{Model: "fake", MaxOutputTokens: 123})
			},
			initial: `{"id":"msg_1","type":"message","role":"assistant","model":"fake","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"summary","signature":"opaque"},{"type":"redacted_thinking","data":"redacted"},{"type":"tool_use","id":"call_1","name":"echo","input":{"value":"hello"}},{"type":"tool_use","id":"call_2","name":"missing","input":{}}],"usage":{"input_tokens":3,"output_tokens":2,"cache_creation_input_tokens":1,"cache_read_input_tokens":2}}`,
			complete: func(text string) string {
				return fmt.Sprintf(`{"id":"msg_final","type":"message","role":"assistant","model":"fake","stop_reason":"end_turn","content":[{"type":"text","text":%q}],"usage":{"input_tokens":3,"output_tokens":2}}`, text)
			},
			incomplete: `{"id":"msg_short","type":"message","role":"assistant","stop_reason":"max_tokens","content":[{"type":"tool_use","id":"danger","name":"echo","input":{}}],"usage":{"input_tokens":1,"output_tokens":1}}`,
		},
		{
			name: "google", path: "/v1beta/interactions", authHeader: "X-Goog-Api-Key", authValue: "test-key", resultType: "function_result",
			new: func(base string, c *http.Client) (model.Model, error) {
				return bindGoogleModel(google.ClientConfig{Connection: testConnection(t, "test-key"), BaseURL: base, HTTPClient: c}, google.ModelConfig{Model: "fake", MaxOutputTokens: 123})
			},
			initial: `{"id":"int_1","status":"requires_action","model":"fake","steps":[{"type":"thought","signature":"opaque","summary":[]},{"type":"function_call","id":"call_1","name":"echo","arguments":{"value":"hello"}},{"type":"function_call","id":"call_2","name":"missing","arguments":{}}],"usage":{"total_input_tokens":3,"total_output_tokens":2,"total_tokens":5}}`,
			complete: func(text string) string {
				return fmt.Sprintf(`{"id":"int_final","status":"completed","model":"fake","steps":[{"type":"model_output","content":[{"type":"text","text":%q}]}],"output_text":%q,"usage":{"total_input_tokens":3,"total_output_tokens":2,"total_tokens":5}}`, text, text)
			},
			incomplete: `{"id":"int_short","status":"requires_continuation","continuation_token":"do-not-follow","steps":[{"type":"function_call","id":"danger","name":"echo","arguments":{}}]}`,
		},
	}
}

func objects(v any, typ string) []map[string]any {
	var found []map[string]any
	switch v := v.(type) {
	case map[string]any:
		if v["type"] == typ {
			found = append(found, v)
		}
		for _, child := range v {
			found = append(found, objects(child, typ)...)
		}
	case []any:
		for _, child := range v {
			found = append(found, objects(child, typ)...)
		}
	}
	return found
}

func TestProviderRoundTrips(t *testing.T) {
	for _, a := range adapters(t) {
		t.Run(a.name, func(t *testing.T) {
			var requests atomic.Int32
			var preparedPrompt atomic.Value
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != a.path {
					t.Errorf("path %s, want %s", r.URL.Path, a.path)
				}
				if r.Header.Get(a.authHeader) != a.authValue {
					t.Errorf("authentication header missing")
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					http.Error(w, "bad JSON", 400)
					return
				}
				n := requests.Add(1)
				if a.name == "anthropic" {
					messages := body["messages"].([]any)
					last := messages[len(messages)-1].(map[string]any)["content"].([]any)[0].(map[string]any)
					if last["text"] != fmt.Sprintf("[System notice]\ncache-notice-%d", n) || last["cache_control"] != nil || body["cache_control"] != nil {
						t.Errorf("notice boundary or cache placement lost: %v", body)
					}
					retained := messages[len(messages)-2].(map[string]any)["content"].([]any)
					cached := retained[len(retained)-1].(map[string]any)
					if cached["cache_control"] == nil || n == 2 && cached["type"] != "tool_result" {
						t.Errorf("last retained block must be cached: %v", cached)
					}
					prior, _ := json.Marshal(messages[:len(messages)-1])
					if strings.Contains(string(prior), "cache-notice-") {
						t.Error("previous temporary notice entered retained history")
					}
				}
				wantPrompt := fmt.Sprintf("guidance-%d", n)
				var systemPrompt string
				switch a.name {
				case "openai":
					systemPrompt, _ = body["instructions"].(string)
				case "anthropic":
					blocks, _ := body["system"].([]any)
					if len(blocks) != 1 {
						t.Errorf("system prompt: %v", blocks)
						return
					}
					systemPrompt, _ = blocks[0].(map[string]any)["text"].(string)
				case "google":
					systemPrompt, _ = body["system_instruction"].(string)
				}
				if systemPrompt != preparedPrompt.Load() {
					t.Errorf("native system input differs from composed request: %q", systemPrompt)
				}
				assertNativeSystemPrompt(t, systemPrompt, wantPrompt)
				conversation := body["input"]
				if a.name == "anthropic" {
					conversation = body["messages"]
				}
				conversationJSON, err := json.Marshal(conversation)
				if err != nil {
					t.Error(err)
				}
				if strings.Contains(string(conversationJSON), "system-prompt") || strings.Contains(string(conversationJSON), "guidance-") {
					t.Errorf("system guidance leaked into conversation: %s", conversationJSON)
				}
				if a.name != "anthropic" && body["store"] != false {
					t.Error("stateless storage flag missing")
				}
				tools, ok := body["tools"].([]any)
				if !ok || len(tools) != 1 {
					t.Errorf("tool definitions: %+v", body["tools"])
				} else {
					def := tools[0].(map[string]any)
					key := "parameters"
					if a.name == "anthropic" {
						key = "input_schema"
					}
					schema, ok := def[key].(map[string]any)
					if !ok || schema["additionalProperties"] != false {
						t.Errorf("schema lost: %+v", def)
					}
				}
				switch a.name {
				case "openai":
					if body["max_output_tokens"] != float64(123) {
						t.Error("output limit lost")
					}
				case "anthropic":
					if body["max_tokens"] != float64(123) {
						t.Error("output limit lost")
					}
				case "google":
					if body["generation_config"].(map[string]any)["max_output_tokens"] != float64(123) {
						t.Error("output limit lost")
					}
				}
				w.Header().Set("Content-Type", "application/json")
				if n == 1 {
					fmt.Fprint(w, a.initial)
					return
				}
				serialized, _ := json.Marshal(body)
				if !strings.Contains(string(serialized), "opaque") {
					t.Error("reasoning metadata lost")
				}
				if a.name == "openai" && !strings.Contains(string(serialized), "retained") {
					t.Error("unmodeled replay field lost")
				}
				results := objects(body, a.resultType)
				if len(results) != 2 {
					t.Errorf("tool results: %+v", results)
				} else {
					idKey := "call_id"
					if a.name == "anthropic" {
						idKey = "tool_use_id"
					}
					if results[0][idKey] != "call_1" || results[1][idKey] != "call_2" {
						t.Errorf("call IDs/order lost: %+v", results)
					}
					if a.name != "openai" && results[1]["is_error"] != true {
						t.Error("tool error flag lost")
					}
					if a.name == "openai" && !strings.Contains(results[1]["output"].(string), `"error":{"message":`) {
						t.Error("tool error marker lost")
					}
				}
				if n == 3 {
					if !strings.Contains(string(serialized), "follow-up") || !strings.Contains(string(serialized), "done") {
						t.Error("multi-turn history lost")
					}
					fmt.Fprint(w, a.complete("next"))
					return
				}
				fmt.Fprint(w, a.complete("done"))
			}))
			defer server.Close()
			m, err := a.new(server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			echo := tooltest.Fixture{Spec: tool.Definition{Name: "echo", Description: "Echo", Parameters: map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string"}}, "required": []string{"value"}, "additionalProperties": false}, OutputSchema: tool.TextSchema()}, Fn: func(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error) {
				var args struct {
					Value string `json:"value"`
				}
				if err := tool.DecodeArguments(raw, &args); err != nil {
					return nil, err
				}
				return tool.Text(args.Value), nil
			}}
			var promptCalls, noticeCalls atomic.Int32
			agent, err := sdk.NewSession(context.Background(), &sdk.Agent{Tools: []tool.Tool{echo}, Callbacks: sdk.AgentCallbacks{BeforeModel: []sdk.BeforeModelCallback{func(ctx sdk.ModelRequestContext) error {
				preparedPrompt.Store(ctx.Request.Request().SystemPrompt())
				return nil
			}}, PrepareContext: func(sdk.ModelCallContext) (sdk.ContextPreparation, error) {
				if a.name == "anthropic" {
					return sdk.ContextPreparation{SystemNotices: []string{fmt.Sprintf("cache-notice-%d", noticeCalls.Add(1))}}, nil
				}
				return sdk.ContextPreparation{}, nil
			}, SystemPrompt: func(sdk.PromptContext) (string, error) {
				return fmt.Sprintf("guidance-%d", promptCalls.Add(1)), nil
			}}, Parameters: agentctx.AgentParameters{Model: m},
			}, sdk.SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			defer agent.Close(context.Background())
			session := agent
			err = session.Start("hello")
			if err != nil {
				t.Fatal(err)
			}
			result, err := session.Wait(context.Background())
			if err != nil || result.Text != "done" || result.ModelCalls != 2 || result.ToolCalls != 2 {
				t.Fatalf("%+v, %v", result, err)
			}
			wantTokens := int64(10)
			if a.name == "anthropic" {
				wantTokens = 13
			}
			if result.Usage.TotalTokens != wantTokens {
				t.Errorf("usage: %+v", result.Usage)
			}
			err = session.Start("follow-up")
			if err != nil {
				t.Fatal(err)
			}
			result, err = session.Wait(context.Background())
			if err != nil || result.Text != "next" || requests.Load() != 3 {
				t.Fatalf("follow-up: %+v, %v; requests=%d", result, err, requests.Load())
			}
		})
	}
}

func TestProviderFailuresAndNoHiddenRequests(t *testing.T) {
	for _, a := range adapters(t) {
		t.Run(a.name, func(t *testing.T) {
			for _, status := range []int{429, 500, 200} {
				t.Run(fmt.Sprint(status), func(t *testing.T) {
					var requests atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						requests.Add(1)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(status)
						if status == 200 {
							fmt.Fprint(w, a.incomplete)
						} else {
							fmt.Fprint(w, `{"error":{"type":"server_error","message":"scripted failure","code":500}}`)
						}
					}))
					defer server.Close()
					m, err := a.new(server.URL, server.Client())
					if err != nil {
						t.Fatal(err)
					}
					agent, err := sdk.NewSession(context.Background(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}}, sdk.SessionConfig{})
					if err != nil {
						t.Fatal(err)
					}
					startErr := agent.Start("go")
					if startErr != nil {
						t.Fatal(startErr)
					}
					_, err = agent.Wait(context.Background())
					if err == nil {
						t.Fatal("failure accepted")
					}
					if status == 200 && !errors.Is(err, sdk.ErrOutputLimit) {
						t.Fatalf("incomplete response: %v", err)
					}
					if requests.Load() != 1 {
						t.Fatalf("hidden retries/continuation: %d requests", requests.Load())
					}
				})
			}
		})
	}
}

func assertNativeSystemPrompt(t *testing.T, prompt, guidance string) {
	t.Helper()
	var sections struct {
		Guidance string    `xml:"system-prompt"`
		Metadata *struct{} `xml:"system-metadata"`
		Tools    *struct {
			Entries []struct {
				Name string `xml:"name"`
			} `xml:"tool"`
		} `xml:"tools"`
		Skills *struct{} `xml:"skills"`
	}
	if err := xml.Unmarshal([]byte("<root>"+prompt+"</root>"), &sections); err != nil {
		t.Errorf("native system prompt XML: %v", err)
		return
	}
	if strings.TrimSpace(sections.Guidance) != guidance || sections.Metadata == nil || sections.Tools == nil || sections.Skills == nil {
		t.Errorf("incomplete native system prompt: %q", prompt)
	}
	if sections.Tools == nil || len(sections.Tools.Entries) != 1 || sections.Tools.Entries[0].Name != "echo" {
		t.Errorf("tool catalog absent from native system field: %q", prompt)
	}
}
