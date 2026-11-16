package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestStaticPromptAndCallbackPrecedence(t *testing.T) {
	wantErr := errors.New("prompt rejected")
	for _, tc := range []struct {
		name     string
		callback sdk.SystemPromptCallback
		want     string
		err      error
	}{
		{name: "static", want: "static guidance"},
		{name: "callback", callback: func(sdk.PromptContext) (string, error) { return "dynamic guidance", nil }, want: "dynamic guidance"},
		{name: "empty callback", callback: func(sdk.PromptContext) (string, error) { return "", nil }},
		{name: "callback error", callback: func(sdk.PromptContext) (string, error) { return "ignored", wantErr }, err: wantErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			definition := sdk.Agent{
				Parameters: agentctx.AgentParameters{SystemPrompt: "static guidance", Model: modelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
					calls++
					if calls != 1 {
						return model.Response{}, fmt.Errorf("extra model request %d", calls)
					}
					sections, err := promptSections(req.SystemPrompt())
					if err != nil {
						return model.Response{}, err
					}
					if strings.TrimSpace(sections["system-prompt"]) != tc.want {
						return model.Response{}, fmt.Errorf("guidance: %q", sections["system-prompt"])
					}
					if req.Messages().Len() != 1 || req.Messages().At(0).Role() != model.User || req.Messages().At(0).Text() != "task" {
						return model.Response{}, fmt.Errorf("guidance leaked into history: %+v", req.Messages())
					}
					return completion("done"), nil
				})},
				Callbacks: sdk.AgentCallbacks{SystemPrompt: tc.callback},
			}
			session := mustSession(t, definition)
			_, err := runSession(session, t.Context(), "task")
			if !errors.Is(err, tc.err) {
				t.Fatalf("run error: %v; want %v", err, tc.err)
			}
			wantCalls := 1
			if tc.err != nil {
				wantCalls = 0
			}
			if calls != wantCalls {
				t.Fatalf("model calls: %d; want %d", calls, wantCalls)
			}
		})
	}
}

func TestDefinitionIsSnapshottedAtConstruction(t *testing.T) {
	dir := t.TempDir()
	originalTool := spec("original_tool")
	originalTool.Parameters["properties"] = map[string]any{"value": map[string]any{"type": "string"}}
	tools := []tool.Tool{tooltest.Fixture{Spec: originalTool, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		return tool.Text("original tool result"), nil
	}}}
	skills := []skill.Definition{{Name: "original-skill", Description: "Original skill description", Path: "original/SKILL.md"}}
	calls := 0
	originalModel := modelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if calls > 4 {
			return model.Response{}, errors.New("unexpected model request")
		}
		sections, err := promptSections(req.SystemPrompt())
		if err != nil {
			return model.Response{}, err
		}
		if strings.TrimSpace(sections["system-prompt"]) != "original guidance" || !strings.Contains(sections["skills"], "Original skill description") || !strings.Contains(sections["skills"], "original-skill") || strings.Contains(req.SystemPrompt(), "replacement") {
			return model.Response{}, fmt.Errorf("changed capabilities or guidance: %s", req.SystemPrompt())
		}
		if req.Tools().Len() != 2 || req.Tools().At(0).Name() != "original_tool" || req.Tools().At(1).Name() != "load_skill" {
			return model.Response{}, fmt.Errorf("changed tools: %+v", req.Tools())
		}
		var schema map[string]any
		if err := req.Tools().At(0).Parameters().Decode(&schema); err != nil {
			return model.Response{}, err
		}
		property := schema["properties"].(map[string]any)["value"].(map[string]any)
		if property["type"] != "string" {
			return model.Response{}, fmt.Errorf("changed tool schema: %+v", property)
		}
		if calls%2 == 1 {
			return batch(call("tool", "original_tool"), model.NewToolCall(model.ToolCallInput{ID: "skill", Name: "load_skill", Arguments: json.RawMessage(`{"name":"original-skill"}`)})), nil
		}
		results := req.Messages().At(req.Messages().Len() - 1).ToolResults()
		if results.Len() != 2 || (results.At(0).HasError()) || resultText(results.At(0)) != "original tool result" || (results.At(1).HasError()) || !strings.HasSuffix(resultText(results.At(1)), "ORIGINAL FILE CONTENT") {
			return model.Response{}, fmt.Errorf("changed selections: %+v", results)
		}
		return completion("done"), nil
	})
	definition := &sdk.Agent{Name: "original", Description: "Original agent", Parameters: agentctx.AgentParameters{Model: originalModel, SystemPrompt: "original guidance", MaxModelCalls: 4}, Tools: tools, Skills: skills}
	definition.Callbacks.SystemPrompt = func(ctx sdk.PromptContext) (string, error) {
		if ctx.Agent.Name != "original" || ctx.Agent.Description != "Original agent" || ctx.Agent.Parameters.MaxModelCalls != 4 {
			return "", fmt.Errorf("changed callback snapshot: %+v", ctx.Agent)
		}
		guidance := ctx.Agent.Parameters.SystemPrompt
		ctx.Agent.Name = "replacement"
		ctx.Agent.Parameters.SystemPrompt = "replacement"
		ctx.Agent.Parameters.MaxModelCalls = 1
		return guidance, nil
	}
	session, err := sdk.NewSession(t.Context(), definition, sdk.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := session.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	// No file existed at construction; loading must observe this later file.
	if err := os.Mkdir(filepath.Join(dir, "original"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "original", "SKILL.md"), []byte("ORIGINAL FILE CONTENT"), 0600); err != nil {
		t.Fatal(err)
	}
	replacement := modelFunc(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{}, errors.New("replacement model invoked")
	})
	definition.Name = "replacement"
	definition.Description = "replacement"
	definition.Parameters = agentctx.AgentParameters{Model: replacement, SystemPrompt: "replacement", MaxModelCalls: 1}
	definition.Callbacks.SystemPrompt = func(sdk.PromptContext) (string, error) { return "", errors.New("replacement callback invoked") }
	tools[0] = tooltest.Fixture{Spec: spec("replacement")}
	originalTool.Parameters["properties"].(map[string]any)["value"].(map[string]any)["type"] = "integer"
	skills[0] = skill.Definition{Name: "replacement", Description: "replacement", Path: "replacement/SKILL.md"}
	parameters := session.Parameters()
	parameters.Model = replacement
	parameters.MaxModelCalls = 1
	snapshot := session.Snapshot()
	snapshot.Name = "replacement"
	snapshot.Parameters.SystemPrompt = "replacement"
	for range 2 {
		result, err := runSession(session, t.Context(), "task")
		if err != nil || result.Text != "done" {
			t.Fatalf("run: %+v, %v", result, err)
		}
	}
	snapshot = session.Snapshot()
	if session.Name() != "original" || session.Description() != "Original agent" || snapshot.Name != "original" || snapshot.Description != "Original agent" || snapshot.Parameters.SystemPrompt != "original guidance" || snapshot.Parameters.MaxModelCalls != 4 || calls != 4 {
		t.Fatalf("changed retained metadata: %+v, calls %d", snapshot, calls)
	}
}

func TestSessionRequiresRootAndModel(t *testing.T) {
	for _, root := range []*sdk.Agent{nil, {}} {
		session, err := sdk.NewSession(t.Context(), root, sdk.SessionConfig{WorkingDir: t.TempDir()})
		if err == nil {
			_ = session.Close(context.Background())
			t.Fatal("missing root/model accepted")
		}
		var configErr *sdk.ConfigError
		if !errors.As(err, &configErr) {
			t.Fatalf("error: %v", err)
		}
	}
}

func TestSessionRejectsCanceledBackend(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	definition := &sdk.Agent{Parameters: agentctx.AgentParameters{
		Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
			t.Error("model called during construction")
			return completion("unexpected"), nil
		}),
	}}
	session, err := sdk.NewSession(ctx, definition, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if session != nil {
		_ = session.Close(context.Background())
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("construction error: %v; want context.Canceled", err)
	}
	var configErr *sdk.ConfigError
	if !errors.As(err, &configErr) {
		t.Fatalf("construction error: %v; want ConfigError", err)
	}
}
