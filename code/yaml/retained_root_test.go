package yaml_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestReloadUsesCurrentHostPathAfterRootReplacement(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	parent := t.TempDir()
	dir := filepath.Join(parent, "workspace")
	writeHarnessFile(t, dir, ".agent/config.yaml", "name: initial\ntools: []\ncompaction: {enabled: false}\n")
	calls := 0
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		if calls != 1 || !strings.Contains(r.SystemPrompt(), "Replacement guidance") || strings.Contains(r.SystemPrompt(), "Retained guidance") {
			return model.Response{}, fmt.Errorf("unexpected reload request %d: %s", calls, r.SystemPrompt())
		}
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
	})}
	s, err := codeyaml.NewSession(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	moved := filepath.Join(parent, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	writeHarnessFile(t, moved, ".agent/config.yaml", "name: retained\nsystem_prompt: Retained guidance\ntools: []\ncompaction: {enabled: false}\n")
	writeHarnessFile(t, dir, ".agent/config.yaml", "name: replacement\nsystem_prompt: Replacement guidance\ntools: []\ncompaction: {enabled: false}\n")
	op, err := codeyaml.ReloadSession(ctx, s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	task, err := op.Wait(ctx)
	if err == nil && task == nil {
		err = s.Start("Continue with the updated configuration.")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || s.Name() != "replacement" || s.Parameters().SystemPrompt != "Replacement guidance" {
		t.Fatalf("reload used another root: calls=%d name=%s prompt=%s", calls, s.Name(), s.Parameters().SystemPrompt)
	}
}

func TestModelRefreshUsesCurrentHostPathAfterRootReplacement(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	parent := t.TempDir()
	dir := filepath.Join(parent, "workspace")
	writeHarnessFile(t, dir, ".agent/config.yaml", "model: {id: test}\ntools: [refresh_catalogs]\ncompaction: {enabled: false}\n")
	writeCatalog := func(root, source string) {
		writeHarnessFile(t, root, ".agent/subagent/reviewer.md", "---\nname: reviewer\ndescription: "+source+" reviewer\nsubagents: []\nskills: []\ntools: []\n---\n"+source+" guidance")
		writeHarnessFile(t, root, ".agent/skills/conventions/SKILL.md", "---\nname: conventions\ndescription: "+source+" conventions\n---\nBody")
	}
	writeCatalog(dir, "Initial")
	calls := 0
	m := harnessModel(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		switch calls {
		case 1:
			return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "refresh", Name: "refresh_catalogs", Arguments: json.RawMessage(`{"subagents":["reviewer"],"skills":["conventions"],"urgency":"urgent"}`)})}})}, nil
		case 2:
			if !strings.Contains(r.SystemPrompt(), "Replacement reviewer") || !strings.Contains(r.SystemPrompt(), "Replacement conventions") || strings.Contains(r.SystemPrompt(), "Retained reviewer") || strings.Contains(r.SystemPrompt(), "Retained conventions") {
				return model.Response{}, fmt.Errorf("refresh read another root: %s", r.SystemPrompt())
			}
			results := 0
			for _, message := range r.Messages().All() {
				for _, result := range message.ToolResults().All() {
					var acknowledgment struct{ Status, Urgency string }
					err := result.Data().Decode(&acknowledgment)
					if !strings.HasPrefix(result.CallID(), "refresh_catalogs-") || result.Name() != "refresh_catalogs" || result.HasError() || err != nil || acknowledgment.Status != "queued" || acknowledgment.Urgency != "urgent" {
						return model.Response{}, fmt.Errorf("unexpected tool result: %+v", result)
					}
					results++
				}
			}
			if results != 1 {
				return model.Response{}, fmt.Errorf("got %d refresh results", results)
			}
			return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
		default:
			return model.Response{}, fmt.Errorf("unexpected request %d", calls)
		}
	})
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: m, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return m, nil }}
	s, err := codeyaml.NewSession(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	moved := filepath.Join(parent, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	writeCatalog(moved, "Retained")
	writeHarnessFile(t, dir, ".agent/config.yaml", "model: {id: test}\ntools: [refresh_catalogs]\ncompaction: {enabled: false}\n")
	writeCatalog(dir, "Replacement")
	err = s.Start("Refresh the available catalogs.")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	d := s.Definition()
	if calls != 2 || len(d.Subagents) != 1 || len(d.Skills) != 1 || d.Subagents[0].Parameters.SystemPrompt != "Replacement guidance" || d.Skills[0].Description != "Replacement conventions" {
		t.Fatalf("wrong retained catalog: calls=%d subagents=%+v skills=%+v", calls, d.Subagents, d.Skills)
	}
}
