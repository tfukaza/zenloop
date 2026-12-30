// Command edit demonstrates search, numbered reads, edits, and model-aware guidance offline.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

type demoModel string

func (m demoModel) ModelID() string { return string(m) }
func (demoModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{}, fmt.Errorf("this demo does not generate model responses")
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	dir, err := os.MkdirTemp("", "zenloop-edit-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	files, err := workspace.Open(dir)
	if err != nil {
		return err
	}
	defer files.Close()
	ctx := tool.Context{Context: context.Background(), Files: files, Agent: &agentctx.Agent{Parameters: agentctx.AgentParameters{Model: demoModel("gpt-5")}}}
	if _, err := files.WriteText(ctx, "example.txt", "one\ntwo\n"); err != nil {
		return err
	}
	registry, err := tool.NewRegistry([]tool.Tool{filetools.EditFile{}, filetools.ReadFile{MaxBytes: 7}, filetools.Search{}, filetools.Glob{}})
	if err != nil {
		return err
	}
	definitions, err := registry.ResolveDefinitions(tool.DescriptionContext{Context: ctx, Agent: ctx.Agent})
	if err != nil {
		return err
	}
	fmt.Println(strings.SplitN(definitions[0].Description(), "\n", 2)[0])
	for _, call := range []model.ToolCall{model.NewToolCall(model.ToolCallInput{Name: "glob", Arguments: json.RawMessage(`{"pattern":"**/*.txt"}`)}), model.NewToolCall(model.ToolCallInput{Name: "read", Arguments: json.RawMessage(`{"path":"example.txt","start_line":2,"end_line":2}`)}), model.NewToolCall(model.ToolCallInput{Name: "edit", Arguments: json.RawMessage(`{"path":"example.txt","old_string":"one","new_string":"ONE"}`)}), model.NewToolCall(model.ToolCallInput{Name: "edit", Arguments: json.RawMessage(`{"path":"example.txt","patch":"*** Begin Patch\n*** Update File: example.txt\n@@\n-two\n+TWO\n*** End Patch"}`)}), model.NewToolCall(model.ToolCallInput{Name: "search", Arguments: json.RawMessage(`{"pattern":"TWO","glob":"**/*.txt"}`)})} {
		data, err := registry.Invoke(ctx, call)
		if err != nil {
			return err
		}
		fmt.Println(string(data.Data))
	}
	// A small text budget demonstrates continuation through the registered tool.
	readArgs := map[string]any{"path": "example.txt"}
	for {
		raw, err := json.Marshal(readArgs)
		if err != nil {
			return err
		}
		data, err := registry.Invoke(ctx, model.NewToolCall(model.ToolCallInput{Name: "read", Arguments: raw}))
		if err != nil {
			return err
		}
		var page filetools.ReadFileOutput
		if err := json.Unmarshal(data.Data, &page); err != nil {
			return err
		}
		fmt.Print(page.Text)
		if page.NextCursor == nil {
			break
		}
		readArgs["cursor"] = *page.NextCursor
	}
	result, err := files.ReadText(ctx, "example.txt", 0)
	if err != nil {
		return err
	}
	fmt.Print(result)
	return nil
}
