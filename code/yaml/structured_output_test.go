package yaml_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/model"
)

const outputSchemaYAML = "output_schema: {type: object, properties: {answer: {type: integer}}, required: [answer], additionalProperties: false}\n"

func TestOutputSchemaConfigBelongsToEachAgent(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".agent/config.yaml", "model: {id: fake}\ntools: []\nsubagents: [plain, structured]\n"+outputSchemaYAML)
	writeHarnessFile(t, dir, ".agent/subagent/plain.md", "---\nname: plain\ndescription: Plain child\nsubagents: []\n---\nPlain prompt\n")
	writeHarnessFile(t, dir, ".agent/subagent/structured.md", "---\nname: structured\ndescription: Structured child\nsubagents: []\n"+strings.ReplaceAll(outputSchemaYAML, "answer", "child_answer")+"---\nStructured prompt\n")
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(nil), ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return harnessModel(nil), nil }}
	loaded, err := loadEffectiveSession(t, t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Root.OutputSchema == nil || loaded.Root.Subagents[0].OutputSchema != nil || loaded.Root.Subagents[1].OutputSchema == nil {
		t.Fatalf("incorrect schema configuration: %+v", loaded.Root)
	}
	if _, ok := loaded.Root.Subagents[1].OutputSchema["properties"].(map[string]any)["child_answer"]; !ok {
		t.Fatal("child schema replaced by root schema")
	}
	override := map[string]any{"type": "object", "properties": map[string]any{"override": map[string]any{"type": "boolean"}}}
	cfg.RootOverrides.OutputSchema = &override
	loaded, err = loadEffectiveSession(t, t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	override["properties"].(map[string]any)["mutation"] = true
	if _, ok := loaded.Root.OutputSchema["properties"].(map[string]any)["override"]; !ok {
		t.Fatal("root override missing")
	}
	if _, ok := loaded.Root.OutputSchema["properties"].(map[string]any)["mutation"]; ok {
		t.Fatal("root schema aliases override")
	}
	if loaded.Root.Subagents[0].OutputSchema != nil {
		t.Fatal("root override leaked to child")
	}
}

func TestOutputSchemaConfigRejectsInvalidSchemas(t *testing.T) {
	for _, value := range []string{"{}", "{type: array}", "{type: object, required: invalid}", "{type: object, '$ref': 'https://external.invalid/schema'}", "null", "{type: object, type: array}"} {
		t.Run(value, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".agent/config.yaml", "tools: []\noutput_schema: "+value+"\n")
			_, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(nil)})
			if err == nil {
				t.Fatal("invalid schema accepted")
			}
		})
	}
}

func TestOutputSchemaReloadSetsAndClears(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".agent/config.yaml", "tools: []\ncompaction: {enabled: false}\n")
	calls := 0
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if calls == 1 {
			found := false
			for _, tool := range req.Tools().All() {
				if tool.Name() == "submit_result" {
					found = true
				}
			}
			if !found {
				t.Error("reload did not enable submission")
			}
			return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "result", Name: "submit_result", Arguments: json.RawMessage(`{"answer":7}`)})}})}, nil
		}
		for _, tool := range req.Tools().All() {
			if tool.Name() == "submit_result" {
				t.Error("reload did not clear submission")
			}
		}
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "plain"})}, nil
	})}
	s, err := codeyaml.NewSession(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	for _, structured := range []bool{true, false} {
		text := "tools: []\ncompaction: {enabled: false}\n"
		if structured {
			text += outputSchemaYAML
		}
		writeHarnessFile(t, dir, ".agent/config.yaml", text)
		op, err := codeyaml.ReloadSession(t.Context(), s, cfg)
		if err != nil {
			t.Fatal(err)
		}
		task, err := op.Wait(t.Context())
		if err == nil && task == nil {
			err = s.Start("Continue with the updated configuration.")
		}
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.Wait(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if structured && string(r.Output) != `{"answer":7}` {
			t.Fatalf("missing output: %+v", r)
		}
		if !structured && (r.Output != nil || strings.TrimSpace(r.Text) != "plain") {
			t.Fatalf("output not cleared: %+v", r)
		}
	}
	if calls != 2 {
		t.Fatalf("unexpected calls: %d", calls)
	}
}
