package google_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
)

func TestProviderMCPRequestAndReplay(t *testing.T) {
	const call = `{"type":"mcp_server_tool_call","id":"mcp_1","name":"lookup","signature":"sign-1","arguments":{}}`
	const result = `{"type":"mcp_server_tool_result","call_id":"mcp_1","signature":"sign-2","result":[]}`
	for _, deferred := range []bool{false, true} {
		t.Run(fmt.Sprint("deferred=", deferred), func(t *testing.T) {
			requests := 0
			transport := providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				requests++
				var body providertest.ToolRequest
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				tools := body.Tools
				if deferred {
					if len(tools) == 0 || tools[0]["type"] != "tool_search" {
						return nil, errors.New("missing server search")
					}
					tools = tools[1:]
				}
				if len(tools) != 1 || tools[0]["type"] != "mcp_server" || tools[0]["name"] != "catalog" ||
					tools[0]["url"] != "https://mcp.invalid/" || (tools[0]["defer_loading"] == true) != deferred {
					return nil, fmt.Errorf("wrong MCP declaration: %v", tools)
				}
				headers, _ := tools[0]["headers"].(map[string]any)
				allowed, _ := tools[0]["allowed_tools"].([]any)
				if headers["Authorization"] != "Bearer rotating-token" || len(allowed) != 1 || allowed[0] != "lookup" {
					return nil, errors.New("missing credential or allowlist")
				}
				if requests == 1 {
					return providertest.JSONResponse(r, http.StatusOK, `{"status":"completed","steps":[`+call+`,`+result+`,{"type":"model_output","content":[{"type":"text","text":"found"}]}]}`), nil
				}
				if len(body.Input) != 5 || string(body.Input[1]) != call || string(body.Input[2]) != result {
					return nil, fmt.Errorf("wrong MCP replay: %s", body.Input)
				}
				return providertest.JSONResponse(r, http.StatusOK, `{"status":"completed","steps":[]}`), nil
			})
			discovery := model.ToolDiscoveryZenLoop
			if deferred {
				discovery = model.ToolDiscoveryProvider
			}
			m, err := bindGoogleModel(google.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: &http.Client{Transport: transport}},
				google.ModelConfig{Model: "gemini-4-neon", Discovery: discovery})
			if err != nil {
				t.Fatal(err)
			}
			input := model.RequestInput{
				ProviderMCP: []model.ProviderMCP{{Name: "catalog", URL: "https://mcp.invalid/", Deferred: deferred, AllowedTools: []string{"lookup"},
					Token: func(context.Context) (string, error) { return "rotating-token", nil }}},
				Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "find it"})},
			}
			out, err := m.Generate(t.Context(), model.NewRequest(input))
			if err != nil || out.StopReason != model.Complete || out.Message.Text() != "found" || out.Message.ToolCalls().Len() != 0 {
				t.Fatalf("MCP result became local work or failed: %+v %v", out, err)
			}
			input.Messages = append(input.Messages, out.Message, model.NewMessage(model.MessageInput{Role: model.User, Text: "next"}))
			if _, err := m.Generate(t.Context(), model.NewRequest(input)); err != nil || requests != 2 {
				t.Fatalf("replay failed: %v", err)
			}
		})
	}
}

func TestProviderMCPFailsClosedBeforeDispatch(t *testing.T) {
	transport := providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		t.Error("dispatched invalid MCP request")
		return nil, errors.New("unexpected request")
	})
	m, err := bindGoogleModel(google.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: &http.Client{Transport: transport}},
		google.ModelConfig{Model: "gemini-4-neon", Discovery: model.ToolDiscoveryZenLoop})
	if err != nil {
		t.Fatal(err)
	}
	for _, deferred := range []bool{false, true} {
		req := model.NewRequest(model.RequestInput{ProviderMCP: []model.ProviderMCP{{Name: "catalog", URL: "https://mcp.invalid/", Deferred: deferred, Token: func(context.Context) (string, error) {
			if deferred {
				t.Error("resolved credentials before validating discovery compatibility")
			}
			return "", errors.New("secret-sentinel")
		}}}})
		_, err := m.Generate(t.Context(), req)
		if err == nil || strings.Contains(err.Error(), "secret-sentinel") {
			t.Fatalf("failure was not sanitized: %v", err)
		}
	}
}
