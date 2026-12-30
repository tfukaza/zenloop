package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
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
	if want := "<system-prompt>\n" + guidance + "\n</system-prompt>"; prompt != want {
		t.Errorf("native system prompt = %q, want %q", prompt, want)
	}
}

func testConnection(t testing.TB, key string) provider.ConnectionConfig {
	t.Helper()
	const name = "ZENLOOP_INTEGRATION_KEY"
	t.Setenv(name, key)
	return provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: name}}
}

func bindGoogleModel(connection google.ClientConfig, config google.ModelConfig) (*google.Model, error) {
	client, err := google.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*google.Model), nil
}
func bindInceptionModel(connection inception.ClientConfig, config inception.ModelConfig) (*inception.Model, error) {
	client, err := inception.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*inception.Model), nil
}
func bindOpenAIModel(connection openai.ClientConfig, config openai.ModelConfig) (*openai.Model, error) {
	client, err := openai.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*openai.Model), nil
}
func bindAnthropicModel(connection anthropic.ClientConfig, config anthropic.ModelConfig) (*anthropic.Model, error) {
	client, err := anthropic.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*anthropic.Model), nil
}

func sourceModel(name string, client *http.Client, connection provider.ConnectionConfig) (model.Model, error) {
	switch name {
	case "openai":
		return bindOpenAIModel(openai.ClientConfig{Connection: connection, HTTPClient: client, BaseURL: "https://credential.invalid/v1"}, openai.ModelConfig{Model: "fake"})
	case "anthropic":
		return bindAnthropicModel(anthropic.ClientConfig{Connection: connection, HTTPClient: client, BaseURL: "https://credential.invalid"}, anthropic.ModelConfig{Model: "fake"})
	case "google":
		return bindGoogleModel(google.ClientConfig{Connection: connection, HTTPClient: client, BaseURL: "https://credential.invalid"}, google.ModelConfig{Model: "fake"})
	default:
		return bindInceptionModel(inception.ClientConfig{Connection: connection, HTTPClient: client, BaseURL: "https://credential.invalid/v1"}, inception.ModelConfig{Model: "fake"})
	}
}

func TestDynamicCredentialsAtHTTPBoundary(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			for _, name := range credential.EnvironmentVariables(a.name) {
				t.Setenv(name, "ambient-key")
			}
			calls := 0
			current := "key-A"
			expectedPath := a.path
			connection := testConnection(t, current)
			client := &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Path != expectedPath {
					t.Errorf("path=%q want %q", r.URL.Path, expectedPath)
				}
				defer r.Body.Close()
				expected := current
				if a.name != "google" {
					expected = "Bearer " + expected
				}
				if got := r.Header.Get(a.authHeader); got != expected {
					t.Errorf("credential header=%q want %q", got, expected)
				}
				body := a.complete("done")
				if strings.HasSuffix(r.URL.Path, "input_tokens") || strings.HasSuffix(r.URL.Path, "count_tokens") {
					body = `{"input_tokens":7}`
				}
				return boundaryResponse(r, http.StatusOK, io.NopCloser(strings.NewReader(body))), nil
			})}
			m, err := sourceModel(a.name, client, connection)
			if err != nil {
				t.Fatal(err)
			}
			if calls != 0 {
				t.Fatal("constructor resolved source")
			}
			for i, key := range []string{"key-A", "key-B"} {
				current = key
				t.Setenv("ZENLOOP_INTEGRATION_KEY", key)
				if _, err := m.Generate(t.Context(), boundaryRequest()); err != nil {
					t.Fatal(err)
				}
				if calls != i+1 {
					t.Fatalf("requests=%d", calls)
				}
			}
			counter := m.(model.InputTokenCounter)
			if a.name == "openai" {
				expectedPath = "/v1/responses/input_tokens"
			}
			if a.name == "anthropic" {
				expectedPath = "/v1/messages/count_tokens"
			}
			count, countErr := counter.CountInputTokens(t.Context(), boundaryRequest())
			if a.name == "openai" || a.name == "anthropic" {
				if countErr != nil || count.Tokens != 7 || calls != 3 {
					t.Fatalf("count: %v", countErr)
				}
			} else if !errors.Is(countErr, model.ErrTokenCountingUnsupported) || calls != 2 {
				t.Fatalf("unsupported count: %v", countErr)
			}
			beforeCalls := calls
			for _, invalid := range []string{"", "a\nb", strings.Repeat("x", 65537)} {
				current = invalid
				t.Setenv("ZENLOOP_INTEGRATION_KEY", invalid)
				if _, err = m.Generate(t.Context(), boundaryRequest()); err == nil || calls != beforeCalls {
					t.Fatal("invalid key reached transport")
				}
			}
			before := calls
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err = m.Generate(ctx, boundaryRequest()); !errors.Is(err, context.Canceled) || calls != before {
				t.Fatal("canceled request resolved credentials")
			}
		})
	}
}

func TestProviderDefaultEnvironment(t *testing.T) {
	names := map[string]string{"openai": "OPENAI_API_KEY", "anthropic": "ANTHROPIC_API_KEY", "google": "GOOGLE_API_KEY", "inception": "INCEPTION_API_KEY"}
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			name := names[a.name]
			t.Setenv(name, "first-key")
			current := "first-key"
			calls := 0
			client := &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				defer r.Body.Close()
				expected := current
				if a.name != "google" {
					expected = "Bearer " + expected
				}
				if r.Header.Get(a.authHeader) != expected {
					t.Error("wrong credential header")
				}
				body := a.complete("done")
				if strings.HasSuffix(r.URL.Path, "input_tokens") || strings.HasSuffix(r.URL.Path, "count_tokens") {
					body = `{"input_tokens":7}`
				}
				return boundaryResponse(r, http.StatusOK, io.NopCloser(strings.NewReader(body))), nil
			})}
			m, err := sourceModel(a.name, client, provider.EnvironmentConnection())
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"first-key", "second-key"} {
				current = key
				t.Setenv(name, key)
				if _, err := m.Generate(t.Context(), boundaryRequest()); err != nil {
					t.Fatal(err)
				}
			}
			if calls != 2 {
				t.Fatalf("requests=%d", calls)
			}
			if a.name == "openai" || a.name == "anthropic" {
				count, err := m.(model.InputTokenCounter).CountInputTokens(t.Context(), boundaryRequest())
				if err != nil || count.Tokens != 7 || calls != 3 {
					t.Fatalf("count=%v err=%v requests=%d", count, err, calls)
				}
			}
			before := calls
			t.Setenv(name, "private\ninvalid")
			if _, err := m.Generate(t.Context(), boundaryRequest()); err == nil || calls != before || strings.Contains(err.Error(), "private") {
				t.Fatal("invalid credential sent or disclosed")
			}
		})
	}
}

func httpAdapters(t testing.TB) []adapter {
	all := adapters(t)
	return append(all, adapter{
		name: "inception", path: "/v1/chat/completions", authHeader: "Authorization", authValue: "Bearer test-key",
		new: func(base string, client *http.Client) (model.Model, error) {
			return bindInceptionModel(inception.ClientConfig{Connection: testConnection(t, "test-key"), BaseURL: base + "/v1", HTTPClient: client}, inception.ModelConfig{Model: "fake"})
		},
		complete: func(text string) string {
			return fmt.Sprintf(`{"id":"complete","model":"fake","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":%q}}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`, text)
		},
	})
}

type boundaryTransport func(*http.Request) (*http.Response, error)

func (f boundaryTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func boundaryResponse(r *http.Request, status int, body io.ReadCloser) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: body, Request: r}
}

func boundaryRequest() model.Request {
	return model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "inspect"})}})
}

func TestProviderHTTPRequestsAndErrors(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
				t.Run(fmt.Sprint(status), func(t *testing.T) {
					var calls atomic.Int32
					client := &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
						calls.Add(1)
						defer r.Body.Close()
						if r.Method != http.MethodPost || r.URL.String() != "https://boundary.invalid/prefix"+a.path {
							return nil, fmt.Errorf("unexpected method or prefixed endpoint: %s %s", r.Method, r.URL)
						}
						if r.Header.Get(a.authHeader) != a.authValue || r.Header.Get("Content-Type") != "application/json" {
							return nil, errors.New("missing authentication or JSON content type")
						}
						if a.name == "anthropic" && r.Header.Get("Anthropic-Version") != "2026-10-21" {
							return nil, errors.New("Anthropic API version missing or changed")
						}
						if _, err := io.ReadAll(r.Body); err != nil {
							return nil, err
						}
						body := a.complete("done")
						if status != http.StatusOK {
							body = `{"error":{"message":"scripted failure","type":"rate_limit_error","code":"slow_down"}}`
						}
						resp := boundaryResponse(r, status, io.NopCloser(strings.NewReader(body)))
						resp.Header.Set("X-Request-Id", "scripted-request")
						resp.Header.Set("Retry-After", "0")
						return resp, nil
					})}
					m, err := a.new("https://boundary.invalid/prefix", client)
					if err != nil {
						t.Fatal(err)
					}
					out, err := m.Generate(context.Background(), boundaryRequest())
					if status == http.StatusOK {
						if err != nil || out.Message.Text() != "done" {
							t.Fatalf("successful response: %+v, %v", out, err)
						}
					} else {
						var apiErr *provider.APIError
						if !errors.As(err, &apiErr) || apiErr.Provider != a.name || apiErr.StatusCode != status || apiErr.RequestID != "scripted-request" || apiErr.Type != "rate_limit_error" || apiErr.Code != "slow_down" || apiErr.Message != "scripted failure" {
							t.Fatalf("HTTP error is not inspectable: %#v, %v", apiErr, err)
						}
					}
					if calls.Load() != 1 {
						t.Fatalf("hidden retries: %d requests", calls.Load())
					}
				})
			}
		})
	}
}

type boundaryBody struct {
	io.Reader
	closed atomic.Int32
}

func (b *boundaryBody) Close() error { b.closed.Add(1); return nil }

type boundaryReader func([]byte) (int, error)

func (f boundaryReader) Read(p []byte) (int, error) { return f(p) }

func TestProviderResponseBodyOwnership(t *testing.T) {
	readErr := errors.New("scripted final read failure")
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			for _, scenario := range []string{"success", "HTTP error", "malformed JSON", "read failure during JSON", "read failure after valid JSON"} {
				t.Run(scenario, func(t *testing.T) {
					status, text := http.StatusOK, a.complete("done")
					if scenario == "HTTP error" {
						status, text = http.StatusBadRequest, `{"error":{"message":"invalid"}}`
					}
					if scenario == "malformed JSON" {
						text = `{"incomplete":`
					}
					if scenario == "read failure during JSON" {
						text = `{"partial":`
					}
					readFailure := strings.HasPrefix(scenario, "read failure")
					var reader io.Reader = strings.NewReader(text)
					if readFailure {
						reader = io.MultiReader(reader, boundaryReader(func([]byte) (int, error) { return 0, readErr }))
					}
					body := &boundaryBody{Reader: reader}
					m, err := a.new("https://boundary.invalid", &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
						r.Body.Close()
						return boundaryResponse(r, status, body), nil
					})})
					if err != nil {
						t.Fatal(err)
					}
					_, err = m.Generate(context.Background(), boundaryRequest())
					if (err == nil) != (scenario == "success") {
						t.Fatalf("unexpected response outcome: %v", err)
					}
					if readFailure && !errors.Is(err, readErr) {
						t.Fatalf("read failure lost: %v", err)
					}
					if body.closed.Load() == 0 {
						t.Fatal("response body remains open")
					}
				})
			}
		})
	}
}

func TestProviderCancellation(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			for _, duringRead := range []bool{false, true} {
				t.Run(fmt.Sprintf("duringRead=%t", duringRead), func(t *testing.T) {
					started := make(chan struct{})
					body := &boundaryBody{}
					m, err := a.new("https://boundary.invalid", &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
						r.Body.Close()
						if !duringRead {
							close(started)
							<-r.Context().Done()
							return nil, r.Context().Err()
						}
						body.Reader = boundaryReader(func([]byte) (int, error) {
							close(started)
							<-r.Context().Done()
							return 0, r.Context().Err()
						})
						return boundaryResponse(r, http.StatusOK, body), nil
					})})
					if err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					done := make(chan error, 1)
					go func() { _, err := m.Generate(ctx, boundaryRequest()); done <- err }()
					select {
					case <-started:
						cancel()
					case <-ctx.Done():
						t.Fatal("request did not reach cancellation boundary")
					}
					select {
					case err := <-done:
						if !errors.Is(err, context.Canceled) {
							t.Fatalf("cancellation identity lost: %v", err)
						}
						if duringRead && body.closed.Load() == 0 {
							t.Fatal("canceled response remains open")
						}
					case <-time.After(3 * time.Second):
						t.Fatal("canceled request did not return")
					}
				})
			}
		})
	}
}

func TestProviderConcurrentRequestsAreIsolated(t *testing.T) {
	const concurrent = 8
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ready := make(chan struct{}, concurrent)
			release := make(chan struct{})
			m, err := a.new("https://boundary.invalid", &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				data, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				text := ""
				for i := range concurrent {
					candidate := fmt.Sprintf("request-%d", i)
					if bytes.Contains(data, []byte(`"`+candidate+`"`)) {
						if text != "" {
							return nil, errors.New("two concurrent prompts in one request")
						}
						text = candidate
					}
				}
				if text == "" {
					return nil, errors.New("request prompt missing")
				}
				ready <- struct{}{}
				select {
				case <-release:
					return boundaryResponse(r, http.StatusOK, io.NopCloser(strings.NewReader(a.complete(text)))), nil
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			})})
			if err != nil {
				t.Fatal(err)
			}
			var workers sync.WaitGroup
			failures := make(chan error, concurrent)
			for i := range concurrent {
				workers.Go(func() {
					want := fmt.Sprintf("request-%d", i)
					out, err := m.Generate(ctx, model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: want})}}))
					if err != nil || out.Message.Text() != want {
						failures <- fmt.Errorf("request %d: text=%q, error=%v", i, out.Message.Text(), err)
					}
				})
			}
			for range concurrent {
				select {
				case <-ready:
				case <-ctx.Done():
					workers.Wait()
					t.Fatal("concurrent requests did not all reach transport")
				}
			}
			close(release)
			workers.Wait()
			close(failures)
			for err := range failures {
				t.Error(err)
			}
		})
	}
}

func TestProvidersRejectNullGenerationResponse(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte("null"))
			}))
			defer server.Close()
			m, err := a.new(server.URL, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			out, err := m.Generate(ctx, model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "hello"})}}))
			if err == nil || !out.Message.Replay().Empty() {
				t.Fatalf("null response accepted: %+v %v", out, err)
			}
			if requests.Load() != 1 {
				t.Fatalf("null response retried: %d", requests.Load())
			}
		})
	}
}

func TestOpenAIInvalidOutputRoleStopsBeforeToolExecution(t *testing.T) {
	var requests, executions atomic.Int32
	client := &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
		r.Body.Close()
		requests.Add(1)
		body := `{"status":"completed","output":[{"type":"function_call","call_id":"call","name":"echo","arguments":"{}","status":"completed"},{"type":"message","role":"system","content":[{"type":"output_text","text":"unexpected guidance"}]}]}`
		return boundaryResponse(r, http.StatusOK, io.NopCloser(strings.NewReader(body))), nil
	})}
	m, err := bindOpenAIModel(openai.ClientConfig{Connection: testConnection(t, "test"), BaseURL: "https://role.invalid/v1", HTTPClient: client}, openai.ModelConfig{Model: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewSession(t.Context(), &sdk.Agent{

		Tools: []tool.Tool{tooltest.Fixture{
			Spec: tool.Definition{Name: "echo", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()},
			Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				executions.Add(1)
				return tool.Text("called"), nil
			},
		}}, Parameters: agentctx.AgentParameters{Model: m},
	}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := session.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	err = session.Start("hello")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := session.Wait(ctx)
	var providerErr *sdk.ProviderError
	if !errors.As(err, &providerErr) || result.ModelCalls != 1 || requests.Load() != 1 || executions.Load() != 0 {
		t.Fatalf("invalid output escaped protocol boundary: result=%+v err=%v requests=%d executions=%d", result, err, requests.Load(), executions.Load())
	}
	history := session.History()
	if history.Len() != 2 || history.At(1).Replay().Empty() || history.At(1).ToolCalls().Len() != 1 || session.Snapshot().Status != sdk.AgentFailed {
		t.Fatalf("failed response was not retained: history=%+v status=%s", history, session.Snapshot().Status)
	}
	if err = session.Start("continue"); !errors.Is(err, sdk.ErrAgentFailed) {
		t.Fatalf("failed response remained resumable: %v", err)
	}
}

func redirectResponse(r *http.Request, target string) *http.Response {
	response := boundaryResponse(r, http.StatusTemporaryRedirect, io.NopCloser(strings.NewReader("")))
	response.Header.Set("Location", target)
	return response
}

func TestProviderRedirectsStayOnConfiguredOrigin(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			for _, target := range []string{
				"https://outside.invalid/collect",
				"https://origin.invalid:8443/collect",
				"http://origin.invalid/collect",
			} {
				t.Run(target, func(t *testing.T) {
					var targets, hooks int
					client := &http.Client{
						CheckRedirect: func(*http.Request, []*http.Request) error { hooks++; return nil },
						Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
							defer r.Body.Close()
							if _, err := io.Copy(io.Discard, r.Body); err != nil {
								return nil, err
							}
							if r.URL.Scheme != "https" || r.URL.Host != "origin.invalid" {
								targets++
								return boundaryResponse(r, http.StatusOK, io.NopCloser(strings.NewReader(a.complete("done")))), nil
							}
							return redirectResponse(r, target), nil
						}),
					}
					m, err := a.new("https://origin.invalid", client)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := m.Generate(t.Context(), boundaryRequest()); err == nil {
						t.Fatal("redirect outside the configured origin succeeded")
					}
					if targets != 0 || hooks != 0 {
						t.Fatalf("unsafe redirect reached target or caller hook: targets=%d hooks=%d", targets, hooks)
					}

					request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://origin.invalid/source", strings.NewReader("caller request"))
					if err != nil {
						t.Fatal(err)
					}
					response, err := client.Do(request)
					if err != nil {
						t.Fatalf("adapter changed caller's redirect policy: %v", err)
					}
					response.Body.Close()
					if targets != 1 || hooks != 1 {
						t.Fatalf("caller's original client no longer follows redirects: targets=%d hooks=%d", targets, hooks)
					}
				})
			}
		})
	}
}

func TestProviderSameOriginRedirectsPreserveRequestAndCallerPolicy(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			for _, reject := range []bool{false, true} {
				t.Run(fmt.Sprintf("callerRejects=%t", reject), func(t *testing.T) {
					policyErr := errors.New("caller rejected redirect")
					var original []byte
					var targets, hooks int
					client := &http.Client{
						CheckRedirect: func(*http.Request, []*http.Request) error {
							hooks++
							if reject {
								return policyErr
							}
							return nil
						},
						Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
							defer r.Body.Close()
							body, err := io.ReadAll(r.Body)
							if err != nil {
								return nil, err
							}
							if r.URL.Path != "/redirected" {
								original = body
								return redirectResponse(r, "/redirected"), nil
							}
							targets++
							if r.Method != http.MethodPost || !bytes.Equal(body, original) || r.Header.Get(a.authHeader) != a.authValue {
								return nil, errors.New("same-origin redirect changed method, body, or credentials")
							}
							return boundaryResponse(r, http.StatusOK, io.NopCloser(strings.NewReader(a.complete("done")))), nil
						}),
					}
					m, err := a.new("https://origin.invalid", client)
					if err != nil {
						t.Fatal(err)
					}
					out, err := m.Generate(t.Context(), boundaryRequest())
					if reject {
						if !errors.Is(err, policyErr) || targets != 0 {
							t.Fatalf("caller rejection lost: err=%v targets=%d", err, targets)
						}
					} else if err != nil || out.Message.Text() != "done" || targets != 1 {
						t.Fatalf("same-origin redirect failed: err=%v targets=%d text=%q", err, targets, out.Message.Text())
					}
					if hooks != 1 {
						t.Fatalf("caller redirect hook invoked %d times", hooks)
					}
				})
			}
		})
	}
}

func TestProviderDefaultRedirectLimit(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
				r.Body.Close()
				calls++
				if calls > 10 {
					return nil, errors.New("default redirect limit was not enforced")
				}
				return redirectResponse(r, "/loop"), nil
			})}
			m, err := a.new("https://origin.invalid", client)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Generate(t.Context(), boundaryRequest()); err == nil || calls != 10 {
				t.Fatalf("redirect loop: err=%v calls=%d", err, calls)
			}
		})
	}
}
