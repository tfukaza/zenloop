package openai_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func TestResponsesMCPWireAndReplay(t *testing.T) {
	const first = `{
	  "status":"completed",
	  "output":[
	    {"type":"mcp_list_tools","server_label":"remote","tools":[{"name":"read","input_schema":{"type":"object"}}]},
	    {"type":"mcp_call","server_label":"remote","name":"read","arguments":"{}","output":"remote result"},
	    {"type":"tool_search_call","execution":"server","status":"completed"},
	    {"type":"tool_search_output","execution":"server","status":"completed",
	      "tools":[{"type":"namespace","name":"local","tools":[{"type":"function","name":"local_lookup"}]}]},
	    {"type":"function_call","namespace":"local","name":"local_lookup","call_id":"local-call","arguments":"{}"}
	  ]
	}`
	var sent []providertest.ToolRequest
	client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		var body providertest.ToolRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		sent = append(sent, body)
		switch {
		case len(sent) == 1:
			return providertest.JSONResponse(r, http.StatusOK, first), nil
		default:
			return providertest.JSONResponse(r, http.StatusOK, `{"status":"completed","output":[]}`), nil
		}
	})}
	m := hostedSearchModel(t, client)
	token := "first-test-token"
	var resolves int
	in := model.RequestInput{
		Tools:          []model.ToolDefinition{providertest.LookupTool("local_lookup", true)},
		ToolNamespaces: []model.ToolNamespace{{Name: "local", Description: "Local lookup tools", Tools: []string{"local_lookup"}}},
		ProviderMCP: []model.ProviderMCP{
			{Name: "remote", URL: "https://remote.example/mcp", Description: "Remote tools", Deferred: true, AllowedTools: []string{"read"},
				Token: func(context.Context) (string, error) { resolves++; return token, nil }},
			{Name: "remote", URL: "https://remote.example/other", AllowedTools: []string{},
				Token: func(context.Context) (string, error) {
					t.Error("resolved disabled server token")
					return "disabled-token", nil
				}},
		},
	}
	req := model.NewRequest(in)
	response, err := m.Generate(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	calls := response.Message.ToolCalls()
	if response.StopReason != model.ToolCalls || calls.Len() != 1 || calls.At(0).Name() != "local_lookup" ||
		!reflect.DeepEqual(response.LoadedTools, []string{"local_lookup"}) || response.Message.Replay().Blocks().Len() != 5 {
		t.Fatalf("response did not retain hosted work and expose the canonical local call: %+v", response)
	}
	token = "second-test-token"
	in.Messages = []model.Message{response.Message, model.NewMessage(model.MessageInput{Role: model.Tool,
		ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "local-call", Name: "local_lookup", Data: json.RawMessage(`{"result":"local"}`)})}})}
	counting, ok := m.(model.InputTokenCounter)
	if !ok {
		t.Fatal("OpenAI must implement counting")
	}
	if _, err := counting.CountInputTokens(t.Context(), model.NewRequest(in)); !errors.Is(err, model.ErrTokenCountingUnsupported) || resolves != 1 || len(sent) != 1 {
		t.Fatalf("counting should not resolve credentials or dispatch, got %v", err)
	}
	if _, err := m.Generate(t.Context(), model.NewRequest(in)); err != nil {
		t.Fatal(err)
	}
	if resolves != 2 || len(sent) != 2 {
		t.Fatalf("got %d credential reads and %d requests", resolves, len(sent))
	}
	for i, want := range []string{"first-test-token", "second-test-token"} {
		tools := sent[i].Tools
		if len(tools) != 3 || tools[0]["type"] != "namespace" || tools[0]["name"] != "local" ||
			tools[0]["description"] != "Local lookup tools" || tools[2]["type"] != "tool_search" {
			t.Fatalf("unexpected catalog: %+v", tools)
		}
		members := tools[0]["tools"].([]any)
		member := members[0].(map[string]any)
		if len(members) != 1 || member["name"] != "local_lookup" || member["defer_loading"] != true {
			t.Fatalf("unexpected namespace members: %+v", members)
		}
		remote := tools[1]
		auth, _ := remote["authorization"].(string)
		if auth != want || remote["type"] != "mcp" || remote["server_label"] != "remote" ||
			remote["server_url"] != "https://remote.example/mcp" || remote["server_description"] != "Remote tools" ||
			remote["defer_loading"] != true || remote["require_approval"] != "never" ||
			!reflect.DeepEqual(remote["allowed_tools"], []any{"read"}) {
			t.Fatalf("unexpected remote MCP request shape")
		}
	}
	followup, _ := json.Marshal(sent[1].Input)
	for _, item := range []string{`"type":"mcp_list_tools"`, `"type":"mcp_call"`, `"type":"tool_search_output"`, `"namespace":"local"`, `"type":"function_call_output"`} {
		if !strings.Contains(string(followup), item) {
			t.Fatalf("missing replay item %s in %s", item, followup)
		}
	}
	if strings.Contains(string(followup), "test-token") {
		t.Fatal("credentials leaked into replay")
	}
}

func TestResponsesProviderMCPCredentialFailuresAreRedacted(t *testing.T) {
	client := &http.Client{Transport: providertest.RoundTripper(func(*http.Request) (*http.Response, error) {
		t.Fatal("dispatched without credentials")
		return nil, nil
	})}
	m := hostedSearchModel(t, client)
	req := model.NewRequest(model.RequestInput{ProviderMCP: []model.ProviderMCP{
		{Name: "remote", URL: "https://remote.example/mcp", Token: func(context.Context) (string, error) {
			return "", errors.New("credential test sentinel")
		}},
	}})
	if _, err := m.Generate(t.Context(), req); err == nil || strings.Contains(err.Error(), "credential test sentinel") {
		t.Fatalf("expected redacted failure, got %v", err)
	}
}

func TestResponsesProviderDiscoveryRequiresSupportedDirectModel(t *testing.T) {
	for _, config := range []struct{ endpoint, name string }{
		{"https://example.invalid/v1", "gpt-6-luna"},
		{"", "gpt-6.2-sol"},
	} {
		if _, err := bindOpenAIModel(openai.ClientConfig{BaseURL: config.endpoint, Connection: providertest.Connection(t, "test")},
			openai.ModelConfig{Model: config.name, Discovery: model.ToolDiscoveryProvider}); err == nil {
			t.Fatal("unsupported provider discovery was accepted")
		}
	}
}
