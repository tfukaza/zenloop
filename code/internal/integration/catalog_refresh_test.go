package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/internal/testfixture"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
)

func TestHostCatalogEditsCanBeRefreshedAndInvoked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	for _, directory := range []string{".zenloop/agents", ".agents/skills/review"} {
		if err := os.MkdirAll(filepath.Join(dir, directory), 0700); err != nil {
			t.Fatal(err)
		}
	}
	config := "model: {id: test}\ncompaction: {enabled: false}\ntools: [write, reload, wait_agent]\n"
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(testfixture.RootYAML(config)), 0600); err != nil {
		t.Fatal(err)
	}
	const agentFile = "---\nname: reviewer\ndescription: File reviewer\ntools: []\nskills: []\nsubagents: []\n---\nReturn CHILD-FROM-FILE."
	const skillFile = "---\nname: review\ndescription: File review guidance\n---\nSKILL-FROM-FILE"
	call := func(id, name string, arguments any) model.ToolCall {
		raw, _ := json.Marshal(arguments)
		return model.NewToolCall(model.ToolCallInput{ID: id, Name: name, Arguments: raw})
	}
	batch := func(calls ...model.ToolCall) model.Response {
		return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: calls})}
	}
	var childCalls atomic.Int32
	child := scriptedModel(func(_ context.Context, r model.Request) (model.Response, error) {
		childCalls.Add(1)
		if !strings.Contains(r.SystemPrompt(), "CHILD-FROM-FILE") {
			return model.Response{}, errors.New("child was not loaded from its written definition")
		}
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "CHILD-FROM-FILE"})}, nil
	})
	step := 0
	root := scriptedModel(func(_ context.Context, r model.Request) (model.Response, error) {
		step++
		var reminder string
		for _, message := range r.Messages().All() {
			if strings.Contains(message.Text(), "<catalog-update>") {
				reminder += message.Text()
			}
			for _, result := range message.ToolResults().All() {
				if result.HasError() {
					return model.Response{}, fmt.Errorf("tool %s failed: %s", result.Name(), result.Error().Message)
				}
			}
		}
		if step != 3 && reminder != "" {
			return model.Response{}, errors.New("reminder arrived before application or survived its request")
		}
		switch step {
		case 1:
			for path, content := range map[string]string{
				".zenloop/agents/reviewer.md":    agentFile,
				".agents/skills/review/SKILL.md": skillFile,
				".zenloop/config.yaml":           testfixture.RootYAML(config + "subagents: [reviewer]\nskills: [review]\n"),
			} {
				if err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0600); err != nil {
					return model.Response{}, err
				}
			}
			return batch(call("ordinary-file", "write", map[string]string{"path": "note.md", "content": "ordinary"})), nil
		case 2:
			if r.Messages().At(r.Messages().Len()-1).ToolResults().Len() != 1 {
				return model.Response{}, errors.New("missing ordinary write result")
			}
			return batch(call("refresh", "reload", map[string]any{})), nil
		case 3:
			for _, want := range []string{`<subagent action="added">reviewer</subagent>`, `<skill action="added">review</skill>`} {
				if !strings.Contains(reminder, want) {
					return model.Response{}, fmt.Errorf("missing applied change %s", want)
				}
			}
			if !strings.Contains(r.SystemPrompt(), "skills://") || strings.Contains(r.SystemPrompt(), "SKILL-FROM-FILE") {
				return model.Response{}, errors.New("skill was not progressively loaded")
			}
			return batch(call("spawn", "spawn_agent", map[string]string{"name": "reviewer", "instruction": "Review"}), call("skill", "load_skill", map[string]string{"name": "review"})), nil
		case 4:
			var taskID string
			foundSkill := false
			for _, message := range r.Messages().All() {
				for _, result := range message.ToolResults().All() {
					if result.Name() == "spawn_agent" {
						var ack struct {
							TaskID string `json:"task_id"`
						}
						if err := result.Data().Decode(&ack); err != nil {
							return model.Response{}, err
						}
						taskID = ack.TaskID
					}
					if result.Name() == "load_skill" {
						foundSkill = true
						var loaded skill.LoadResult
						if err := result.Data().Decode(&loaded); err != nil || !strings.Contains(loaded.Instructions, "SKILL-FROM-FILE") {
							return model.Response{}, errors.New("written skill instructions were not returned")
						}
					}
				}
			}
			if taskID == "" || !foundSkill {
				return model.Response{}, errors.New("spawn did not return a task")
			}
			return batch(call("wait", "wait_agent", map[string]string{"task_id": taskID})), nil
		case 5:
			joined := ""
			for _, message := range r.Messages().All() {
				joined += message.Text()
			}
			if !strings.Contains(joined, "CHILD-FROM-FILE") {
				return model.Response{}, errors.New("child completion did not reach the parent")
			}
			return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "Verified both written catalogs"})}, nil
		default:
			return model.Response{}, errors.New("unexpected extra model request")
		}
	})
	session, err := codeyaml.NewSession(ctx, codeyaml.SessionConfig{WorkingDir: dir, Model: root, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return child, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	err = session.Start("Create and use a reviewer and skill")
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.Wait(ctx)
	if err != nil || result.Text != "Verified both written catalogs" || childCalls.Load() != 1 {
		t.Fatalf("result=%+v error=%v child calls=%d", result, err, childCalls.Load())
	}
	if err := session.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	for _, message := range session.History().All() {
		if strings.Contains(message.Text(), "<catalog-update>") {
			t.Fatal("catalog reminder was stored in conversation history")
		}
	}
}
