// Command bundled-skills demonstrates compiled resources without a provider or network.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
)

//go:embed files docs
var bundled embed.FS

type echo struct{}

func (echo) Definition() tool.Definition {
	return tool.Definition{Name: "echo", Description: "Echo a JSON object.", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}
}
func (t echo) Execute(ctx tool.Context, args json.RawMessage) (tool.Result, error) {
	data, err := t.executeObject(ctx, args)
	return tool.Result{Data: data}, err
}
func (echo) executeObject(_ tool.Context, args json.RawMessage) (json.RawMessage, error) {
	return args, nil
}

type demoModel struct{ step int }

func (*demoModel) ModelID() string { return "bundled-demo" }
func (m *demoModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	for _, message := range r.Messages().All() {
		for _, result := range message.ToolResults().All() {
			if result.HasError() {
				return model.Response{}, fmt.Errorf("tool failed: %s", result.Error().Message)
			}
		}
	}
	calls := []struct{ name, args string }{{"load_skill", `{"name":"demo"}`}, {"read", `{"path":"skills://demo/references/guide.md"}`}, {"read", `{"path":"docs://overview.md"}`}, {"run_skill_script", `{"skill":"demo","script":"echo","arguments":{"message":"compiled script ran"}}`}}
	if m.step == len(calls) {
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "Embedded skill, reference, docs, and compiled script loaded successfully."})}, nil
	}
	call := calls[m.step]
	m.step++
	return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: fmt.Sprintf("call-%d", m.step), Name: call.name, Arguments: json.RawMessage(call.args)})}})}, nil
}
func run() error {
	files, err := fs.Sub(bundled, "files")
	if err != nil {
		return err
	}
	docs, err := fs.Sub(bundled, "docs")
	if err != nil {
		return err
	}
	a := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: &demoModel{}, SystemPrompt: "Use the bundled demo skill."}, Docs: docs, Skills: []skill.Definition{{Name: "demo", Description: "Embedded demo", Instructions: "Read references/guide.md, then invoke the echo script.", Files: files, Scripts: []tool.Tool{echo{}}}}, Tools: []tool.Tool{filetools.ReadFile{}, skill.Dispatcher{}}}
	s, err := sdk.NewSession(context.Background(), a, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer s.Close(context.Background())
	if err := s.Start("Run the demo."); err != nil {
		return err
	}
	result, err := s.Wait(context.Background())
	if err != nil {
		return err
	}
	fmt.Println(result.Text)
	return nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
