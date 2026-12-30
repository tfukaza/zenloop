// Command mcp demonstrates direct deferred-tool loading over a real stdio server.
// It uses a deterministic model and needs no provider credentials or network.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/mcp"
	"github.com/tfukaza/zenloop/sdk/model"
	"os"
	"time"
)

type demoModel struct {
	name string
	step int
}

func (*demoModel) ModelID() string { return "mcp-demo" }
func (m *demoModel) Generate(_ context.Context, request model.Request) (model.Response, error) {
	for _, message := range request.Messages().All() {
		for _, result := range message.ToolResults().All() {
			if result.HasError() {
				return model.Response{}, fmt.Errorf("tool failed: %s", result.Error().Message)
			}
		}
	}
	if m.step == 2 {
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "Loaded a known tool directly and invoked the stdio MCP server."})}, nil
	}
	name := m.name
	args := json.RawMessage(`{"message":"hello"}`)
	if m.step == 0 {
		name = "load_tools"
		args, _ = json.Marshal(map[string]any{"names": []string{m.name}})
	}
	visible := false
	for _, definition := range request.Tools().All() {
		visible = visible || definition.Name() == m.name
	}
	if visible != (m.step == 1) {
		return model.Response{}, fmt.Errorf("unexpected native exposure at step %d", m.step)
	}
	m.step++
	return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: fmt.Sprintf("call-%d", m.step), Name: name, Arguments: args})}})}, nil
}
func run(ctx context.Context) error {
	if len(os.Args) > 1 && os.Args[1] == "serve" {
		server := protocol.NewServer(&protocol.Implementation{Name: "demo", Version: "1"}, nil)
		server.AddTool(&protocol.Tool{Name: "echo", Description: "Echo a message.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"message": map[string]any{"type": "string"}}, "required": []string{"message"}}}, func(_ context.Context, request *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
			return &protocol.CallToolResult{Content: []protocol.Content{&protocol.TextContent{Text: string(request.Params.Arguments)}}}, nil
		})
		return server.Run(ctx, &protocol.StdioTransport{})
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	client, err := mcp.Connect(ctx, map[string]mcp.ServerConfig{"demo": {Command: executable, Args: []string{"serve"}}})
	if err != nil {
		return err
	}
	defer client.Close()
	server, ok := client.Server("demo")
	if !ok || len(server.Tools) != 1 {
		return fmt.Errorf("expected one tool from the demo server")
	}
	remote := server.Tools[0].Tool.Definition().Name
	session, err := sdk.NewSession(ctx, &sdk.Agent{
		Parameters: agentctx.AgentParameters{Model: &demoModel{name: remote}},
		MCPServers: []sdk.MCPServer{{Name: server.Name, Description: server.Description, Tools: server.Tools, Helpers: server.Helpers}},
	}, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	if err = session.Start("Use the known echo tool."); err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)
	return nil
}
func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
