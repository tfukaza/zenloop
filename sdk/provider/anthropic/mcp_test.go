package anthropic_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
)

func TestProviderMCPAllowlistAndPauseReplay(t *testing.T) {
	const native = `[{"type":"mcp_tool_use","name":"lookup","id":"mcpu_1","server_name":"catalog","input":{}},{"type":"mcp_tool_result","tool_use_id":"mcpu_1","content":[{"type":"text","text":"found"}],"future":true}]`
	calls, resolved := 0, 0
	transport := providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		if !strings.Contains(r.Header.Get("Anthropic-Beta"), "mcp-client-2025-11-20") {
			return nil, errors.New("missing MCP beta")
		}
		var body struct {
			Servers []map[string]any `json:"mcp_servers"`
			Tools   []struct {
				Type, Name string
				Server     string                               `json:"mcp_server_name"`
				Default    struct{ Enabled, DeferLoading bool } `json:"default_config"`
				Configs    map[string]struct {
					Enabled  bool
					Deferred bool `json:"defer_loading"`
				}
			}
			Messages []struct{ Content json.RawMessage }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		if len(body.Servers) != 1 || body.Servers[0]["name"] != "catalog" ||
			body.Servers[0]["authorization_token"] != fmt.Sprint("token-", calls) {
			return nil, errors.New("wrong MCP server declaration")
		}
		if len(body.Tools) != 2 || body.Tools[0].Name != "tool_search_tool_regex" ||
			body.Tools[1].Type != "mcp_toolset" || body.Tools[1].Server != "catalog" ||
			body.Tools[1].Default.Enabled || len(body.Tools[1].Configs) != 1 ||
			!body.Tools[1].Configs["lookup"].Enabled || !body.Tools[1].Configs["lookup"].Deferred {
			return nil, fmt.Errorf("wrong MCP toolset or search: %+v", body.Tools)
		}
		if calls == 1 {
			return providertest.JSONResponse(r, http.StatusOK, `{"stop_reason":"pause_turn","content":`+native+`}`), nil
		}
		if len(body.Messages) != 2 || string(body.Messages[1].Content) != native {
			return nil, errors.New("changed native MCP replay")
		}
		return providertest.JSONResponse(r, http.StatusOK, `{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}`), nil
	})
	m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: &http.Client{Transport: transport}},
		anthropic.ModelConfig{Discovery: model.ToolDiscoveryProvider, Model: "claude-sonnet-5-5"})
	if err != nil {
		t.Fatal(err)
	}
	input := model.RequestInput{
		Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "find it"})},
		ProviderMCP: []model.ProviderMCP{
			{Name: "catalog", URL: "https://mcp.invalid/", Deferred: true, AllowedTools: []string{"lookup"}, Token: func(context.Context) (string, error) {
				resolved++
				return fmt.Sprint("token-", resolved), nil
			}},
			{Name: "disabled", AllowedTools: []string{}, Token: func(context.Context) (string, error) { return "", errors.New("disabled credential resolved") }},
		},
	}
	if _, err := m.CountInputTokens(t.Context(), model.NewRequest(input)); !errors.Is(err, model.ErrTokenCountingUnsupported) || resolved != 0 || calls != 0 {
		t.Fatalf("MCP token counting dispatched or resolved a token: %v", err)
	}
	out, err := m.Generate(t.Context(), model.NewRequest(input))
	if err != nil || out.StopReason != model.Continue || out.Message.ToolCalls().Len() != 0 {
		t.Fatalf("provider pause declined or became local tool work: %+v %v", out, err)
	}
	input.Messages = append(input.Messages, out.Message)
	out, err = m.Generate(t.Context(), model.NewRequest(input))
	if err != nil || out.Message.Text() != "done" || calls != 2 || resolved != 2 {
		t.Fatalf("provider continuation failed: %+v %v", out, err)
	}
}
