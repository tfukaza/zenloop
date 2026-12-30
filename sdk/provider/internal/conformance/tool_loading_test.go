package conformance_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

// TestNativeHostedToolLoading omits OpenRouter and Inception, which have no
// native (hosted) tool loading; only the portable path applies to them.
func TestNativeHostedToolLoading(t *testing.T) {
	for _, tc := range []struct {
		name, host, searchType, emptyReply, hostedReply string
	}{
		{
			name: "openai", host: "api.openai.com", searchType: "tool_search",
			emptyReply: `{"status":"completed","output":[]}`,
			hostedReply: `{"status":"completed","output":[
				{"type":"tool_search_output","execution":"server","call_id":null,"status":"completed","tools":[{"type":"function","name":"unpaired"}]},
				{"type":"tool_search_call","execution":"server","call_id":null,"status":"completed","arguments":{"paths":["crm"]}},
				{"type":"tool_search_output","execution":"server","call_id":null,"status":"completed","tools":[{"type":"namespace","name":"crm","tools":[{"type":"function","name":"lookup"},{"type":"custom","name":"ignored"}]}]},
				{"type":"function_call","name":"lookup","namespace":"crm","call_id":"call","arguments":"{}"}]}`,
		},
		{
			name: "anthropic", host: "api.anthropic.com", searchType: "tool_search_tool_regex_20251119",
			emptyReply: `{"stop_reason":"end_turn","content":[]}`,
			hostedReply: `{"stop_reason":"tool_use","content":[
				{"type":"server_tool_use","id":"srvtoolu_search","name":"tool_search_tool_regex","input":{"pattern":"lookup"}},
				{"type":"tool_search_tool_result","tool_use_id":"unpaired","content":{"type":"tool_search_tool_search_result","tool_references":[{"type":"tool_reference","tool_name":"unpaired"}]}},
				{"type":"tool_search_tool_result","tool_use_id":"srvtoolu_search","content":{"type":"tool_search_tool_search_result","tool_references":[{"type":"tool_reference","tool_name":"lookup"},{"type":"other","tool_name":"ignored"}]}},
				{"type":"tool_use","id":"call","name":"lookup","input":{}}]}`,
		},
		{
			name: "google", host: "generativelanguage.googleapis.com", searchType: "tool_search",
			emptyReply: `{"status":"completed","steps":[]}`,
			hostedReply: `{"status":"requires_action","steps":[
				{"type":"tool_search_call","id":"tsc_search","arguments":{"function_names":["lookup"]},"signature":"opaque-search"},
				{"type":"tool_search_result","call_id":"unpaired","result":[{"type":"function","name":"unpaired"}],"signature":"opaque-unpaired"},
				{"type":"tool_search_result","call_id":"tsc_search","result":[{"type":"function","name":"lookup"},{"type":"other","name":"ignored"}],"signature":"opaque-result"},
				{"type":"function_call","id":"call","name":"lookup","arguments":{},"signature":"opaque-call"}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, direct := range []bool{true, false} {
				label := "gateway"
				if direct {
					label = "direct"
				}
				t.Run(label, func(t *testing.T) {
					var requests []providertest.ToolRequest
					httpClient := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
						expectedHost := "gateway.invalid"
						if direct {
							expectedHost = tc.host
						}
						if r.URL.Host != expectedHost {
							t.Errorf("host = %q, want %q", r.URL.Host, expectedHost)
						}
						var body providertest.ToolRequest
						if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
							return nil, err
						}
						requests = append(requests, body)
						reply := tc.emptyReply
						if direct && len(requests) == 1 {
							reply = tc.hostedReply
						}
						return providertest.JSONResponse(r, http.StatusOK, reply), nil
					})}
					m := bindToolLoadingModel(t, tc.name, "server", direct, httpClient)
					if hosted := model.HostedDeferredSearch(m); hosted != direct {
						t.Fatalf("hosted deferred search = %t, want %t", hosted, direct)
					}
					user := model.NewMessage(model.MessageInput{Role: model.User, Text: "Find the case"})
					req := model.RequestInput{
						Messages:       []model.Message{user},
						Tools:          []model.ToolDefinition{providertest.LookupTool("lookup", true)},
						ToolNamespaces: []model.ToolNamespace{{Name: "crm", Description: "Customer records", Tools: []string{"lookup"}}},
					}
					reply, err := m.Generate(t.Context(), model.NewRequest(req))
					if err != nil {
						t.Fatal(err)
					}
					var hasSearch, deferred bool
					for _, tool := range requests[0].Tools {
						hasSearch = hasSearch || tool["type"] == tc.searchType
						if direct && tc.name == "openai" && tool["type"] == "namespace" && tool["name"] == "crm" {
							members, ok := tool["tools"].([]any)
							if !ok || len(members) != 1 || tool["description"] != "Customer records" {
								t.Fatalf("unexpected namespace: %+v", tool)
							}
							member := members[0].(map[string]any)
							deferred = member["name"] == "lookup" && member["defer_loading"] == true
						}
						if direct && tc.name != "openai" && tool["name"] == "lookup" {
							description, _ := tool["description"].(string)
							deferred = tool["defer_loading"] == true && strings.Contains(description, "Namespace crm: Customer records")
						}
					}
					if hasSearch != direct || deferred != direct {
						t.Fatalf("tool projection = %+v", requests[0].Tools)
					}
					if !direct {
						return
					}
					if !slices.Equal(reply.LoadedTools, []string{"lookup"}) || reply.Message.ToolCalls().Len() != 1 {
						t.Fatalf("hosted search became an SDK tool call or reported unpaired tools: %+v", reply)
					}
					call := reply.Message.ToolCalls().At(0)
					result := model.NewToolResult(model.ToolResultInput{CallID: call.ID(), Name: call.Name(), Data: json.RawMessage(`{"case":"A"}`)})
					req.Messages = append(req.Messages, reply.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{result}}))
					if _, err := m.Generate(t.Context(), model.NewRequest(req)); err != nil {
						t.Fatal(err)
					}
					replayed := requests[1].Input
					if tc.name == "anthropic" {
						var assistant struct{ Content []json.RawMessage }
						if err := json.Unmarshal(requests[1].Messages[1], &assistant); err != nil {
							t.Fatal(err)
						}
						replayed = assistant.Content
					} else {
						replayed = replayed[1 : len(replayed)-1]
					}
					if len(replayed) != reply.Message.Replay().Blocks().Len() {
						t.Fatalf("native replay blocks = %d", len(replayed))
					}
					for i, block := range reply.Message.Replay().Blocks().All() {
						var want, got any
						if err := block.Decode(&want); err != nil {
							t.Fatal(err)
						}
						if err := json.Unmarshal(replayed[i], &got); err != nil || !reflect.DeepEqual(want, got) {
							t.Fatalf("native replay block %d changed: %s", i, replayed[i])
						}
					}
				})
			}
		})
	}
}

// TestInlineToolUpdatesUseSameGenerationAndCountingInput covers the adapters
// with both inline tool updates and a counting endpoint. Google, OpenRouter, and
// Inception send no inline updates and return ErrTokenCountingUnsupported.
func TestInlineToolUpdatesUseSameGenerationAndCountingInput(t *testing.T) {
	for _, vendor := range []string{"openai", "anthropic"} {
		t.Run(vendor, func(t *testing.T) {
			var sent []providertest.ToolRequest
			httpClient := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				var body providertest.ToolRequest
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				sent = append(sent, body)
				reply := `{"status":"completed","output":[]}`
				if vendor == "anthropic" {
					reply = `{"stop_reason":"end_turn","content":[]}`
					if !strings.Contains(r.Header.Get("Anthropic-Beta"), "inline-tools-2026-09-15") {
						t.Error("missing tool update beta")
					}
				}
				if strings.HasSuffix(r.URL.Path, "tokens") {
					reply = `{"input_tokens":7}`
				}
				return providertest.JSONResponse(r, http.StatusOK, reply), nil
			})}
			m := bindToolLoadingModel(t, vendor, "server", true, httpClient)
			previous := providertest.LookupTool("previous", false)
			addition := providertest.LookupTool("addition", false)
			user := model.NewMessage(model.MessageInput{Role: model.User, Text: "Before the change"})
			notice := model.NewMessage(model.MessageInput{Role: model.Developer, Text: "[System notice]\nWorking"})
			base := model.RequestInput{Messages: []model.Message{user}, Tools: []model.ToolDefinition{previous}}
			if _, err := m.Generate(t.Context(), model.NewRequest(base)); err != nil {
				t.Fatal(err)
			}
			base.ActiveTools = []model.ToolDefinition{addition}
			base.ToolUpdates = []model.ToolUpdate{{
				BeforeMessage: 1, Added: model.NewList([]model.ToolDefinition{addition}), Removed: model.NewList([]string{"previous"}),
			}}
			base.RequestOnlyMessages = []model.Message{notice}
			req := model.NewRequest(base)
			if _, err := m.Generate(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			if _, err := m.(model.InputTokenCounter).CountInputTokens(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(sent[0].Tools, sent[1].Tools) || !reflect.DeepEqual(sent[1], sent[2]) {
				t.Fatalf("leading roster or count input changed")
			}
			if vendor == "openai" {
				got := sent[1]
				if len(got.Input) != 4 || !reflect.DeepEqual(got.Input[:2], sent[0].Input) ||
					!strings.Contains(string(got.Input[2]), `"type":"additional_tools"`) {
					t.Fatalf("Responses update: %+v", got)
				}
				want := `{"mode":"auto","tools":[{"name":"addition","type":"function"},{"type":"tool_search"}],"type":"allowed_tools"}`
				if string(got.ToolChoice) != want {
					t.Fatalf("unexpected callable tools after removal: %s", got.ToolChoice)
				}
				base.ActiveTools = []model.ToolDefinition{}
				base.ToolUpdates[0].Added = model.List[model.ToolDefinition]{}
				if _, err := m.Generate(t.Context(), model.NewRequest(base)); err != nil {
					t.Fatal(err)
				}
				if got := string(sent[3].ToolChoice); got != `"none"` {
					t.Fatalf("last removal tool choice = %s", got)
				}
			} else {
				got := sent[1].Messages
				if len(got) != 3 || !strings.Contains(string(got[1]), `"role":"system"`) ||
					!strings.Contains(string(got[1]), `"type":"tool_removal"`) || !strings.Contains(string(got[1]), `"type":"tool_definition"`) {
					t.Fatalf("Messages update: %s", got)
				}
				base.ToolUpdates[0].BeforeMessage = 0
				if _, err := m.Generate(t.Context(), model.NewRequest(base)); err == nil {
					t.Fatal("Claude projected a tool change before the first user turn")
				}
				base.Messages = append(base.Messages, model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}))
				base.ToolUpdates[0].BeforeMessage = 2
				prepared, err := model.PrepareRequest(t.Context(), m, model.NewRequest(base), false)
				if err != nil {
					t.Fatal(err)
				}
				if restart, _ := prepared.ToolPrefixRestart(); !restart || prepared.Request().ToolUpdates().Len() != 0 {
					t.Fatal("Claude did not reset for the invalid latest placement")
				}
				if _, err := prepared.TokenCount(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Generate(t.Context(), prepared.Request()); err != nil {
					t.Fatal(err)
				}
				if len(sent) != 5 || !reflect.DeepEqual(sent[3], sent[4]) || sent[4].Tools[0]["name"] != "addition" {
					t.Fatalf("Claude reset was not counted and sent with the new roster: %v", sent)
				}
			}
		})
	}
}

func bindToolLoadingModel(t *testing.T, vendor, mode string, direct bool, httpClient *http.Client) model.Model {
	t.Helper()
	connection := providertest.Connection(t, "test")
	if !direct {
		connection = provider.ConnectionConfig{Gateway: &provider.GatewayConfig{
			URL: "https://gateway.invalid/route", Credential: connection.Credential,
		}}
	}
	discovery := model.ToolDiscoveryZenLoop
	if mode == "server" {
		discovery = ""
	}
	var bound model.Model
	var err error
	switch vendor {
	case "openai":
		bound, err = bindOpenAIModel(openai.ClientConfig{Connection: connection, HTTPClient: httpClient},
			openai.ModelConfig{Discovery: discovery, Model: "gpt-6-luna", Options: openai.Options{NativeToolLoading: true}})
	case "anthropic":
		bound, err = bindAnthropicModel(anthropic.ClientConfig{Connection: connection, HTTPClient: httpClient},
			anthropic.ModelConfig{Discovery: discovery, Model: "claude-sonnet-5-5", Options: anthropic.Options{NativeToolLoading: true, DisablePromptCaching: true}})
	case "google":
		bound, err = bindGoogleModel(google.ClientConfig{Connection: connection, HTTPClient: httpClient},
			google.ModelConfig{Discovery: discovery, Model: "gemini-4-neon", Options: google.Options{NativeToolLoading: mode == "client"}})
	}
	if err != nil {
		t.Fatal(err)
	}
	return bound
}
