package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

type scriptedModel func(context.Context, model.Request) (model.Response, error)

func (scriptedModel) ModelID() string { return "test" }

func (f scriptedModel) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	return f(ctx, r)
}

func TestSkillToWrittenArtifact(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix script")
	}
	dir := t.TempDir()
	if err := os.CopyFS(filepath.Join(dir, "skills"), os.DirFS("../../examples/skills")); err != nil {
		t.Fatal(err)
	}
	step := 0
	var reference, scriptOutput string
	m := scriptedModel(func(ctx context.Context, r model.Request) (model.Response, error) {
		step++
		var previous string
		if step > 1 {
			results := r.Messages().At(r.Messages().Len() - 1).ToolResults()
			if results.Len() != 1 || (results.At(0).HasError()) {
				return model.Response{}, fmt.Errorf("tool failed: %+v", results)
			}
			previous = results.At(0).Data().String()
		}
		request := func(name string, args any) model.Response {
			raw, _ := json.Marshal(args)
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: fmt.Sprint(step), Name: name, Arguments: raw})}}), StopReason: model.ToolCalls}
		}
		switch step {
		case 1:
			return request("load_skill", map[string]string{"name": "write-greeting"}), nil
		case 2:
			if !strings.Contains(previous, "scripts/greet.sh") {
				return model.Response{}, fmt.Errorf("skill instructions not loaded")
			}
			return request("read", map[string]string{"path": "skills/write-greeting/references/greeting.txt"}), nil
		case 3:
			var output tool.TextResult
			if err := json.Unmarshal([]byte(previous), &output); err != nil {
				return model.Response{}, err
			}
			if output.Text != "1: Hello from Zenloop's reference file.\n" {
				return model.Response{}, fmt.Errorf("numbered reference: %q", output.Text)
			}
			reference = strings.TrimPrefix(output.Text, "1: ")
			return request("bash", map[string]string{"command": "sh skills/write-greeting/scripts/greet.sh"}), nil
		case 4:
			var output builtin.ShellOutput
			if err := json.Unmarshal([]byte(previous), &output); err != nil {
				return model.Response{}, err
			}
			scriptOutput = output.Stdout
			return request("write", map[string]string{"path": "greeting.txt", "content": reference + scriptOutput}), nil
		case 5:
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "Wrote greeting.txt"}), StopReason: model.Complete}, nil
		default:
			return model.Response{}, fmt.Errorf("unexpected model call %d", step)
		}
	})
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	skills, discoverErr := codeyaml.DiscoverSkills(t.Context(), files, []string{"skills"})
	closeErr := files.Close()
	if discoverErr != nil || closeErr != nil {
		t.Fatalf("discover: %v, close: %v", discoverErr, closeErr)
	}
	a, err := sdk.NewSession(context.Background(), &sdk.Agent{Skills: skills, Tools: []tool.Tool{builtin.ReadFile{}, builtin.WriteFile{}, builtin.Shell{}}, Callbacks: sdk.AgentCallbacks{}, Parameters: agentctx.AgentParameters{Model: m}}, sdk.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	err = a.Start("write a greeting")
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.Wait(context.Background())
	if err != nil || result.ToolCalls != 4 || result.ModelCalls != 5 {
		t.Fatalf("%+v, %v", result, err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "greeting.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "Hello from Zenloop's reference file.\nHello from the skill script.\n" {
		t.Fatalf("artifact: %s", body)
	}
}
