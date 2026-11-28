package yaml_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestRestoredCallerReadsAssignedDefinitionBySourceFilename(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: test}\nsubagents: [reviewer]\ntools: [read]\ncompaction: {enabled: false}\n")
	writeHarnessFile(t, dir, ".zenloop/agents/different-filename.md", "---\nname: reviewer\ndescription: Performs review\n---\nassigned source marker")
	writeHarnessFile(t, dir, ".zenloop/agents/private.md", "---\nname: other\ndescription: Other helper\n---\nprivate source marker")
	client := harnessModel(func(_ context.Context, request model.Request) (model.Response, error) {
		last := request.Messages().At(request.Messages().Len() - 1)
		if results := last.ToolResults(); results.Len() != 0 {
			if results.Len() != 2 || results.At(0).HasError() || !strings.Contains(results.At(0).Data().String(), "assigned source marker") || !results.At(1).HasError() {
				return model.Response{}, fmt.Errorf("restored grants returned wrong tool results")
			}
			return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "verified"})}, nil
		}
		var calls []model.ToolCall
		for _, name := range []string{"different-filename.md", "private.md"} {
			args, _ := json.Marshal(map[string]string{"path": ".zenloop/agents/" + name})
			calls = append(calls, model.NewToolCall(model.ToolCallInput{ID: name, Name: "read", Arguments: args}))
		}
		return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: calls})}, nil
	})
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: client, ResolveModel: (&modelRecorder{}).factory}
	_, recipe, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	setup, _, _, err := codeyaml.OpenSession(t.Context(), cfg, codeyaml.OpenOptions{Recipe: recipe})
	if err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(context.Background()) })
	task, err := session.StartInputTask(sdk.UserMessage{Text: "inspect assigned definition"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(t.Context())
	if err != nil || result.Text != "verified" {
		t.Fatalf("verification: %+v, %v", result, err)
	}
}
