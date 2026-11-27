package yaml_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestHarnessShellEnvironmentAcrossDefinitions(t *testing.T) {
	t.Setenv("ZENLOOP_ALLOWED", "visible")
	t.Setenv("ZENLOOP_OTHER", "also-visible")
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: fake}\ntools: [bash]\nsubagents: [child]\n")
	writeHarnessFile(t, dir, ".zenloop/agents/child.md", "---\nname: child\ndescription: Helper\ntools: [bash]\nsubagents: []\n---\nHelp.")
	cfg, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return harnessModel(nil), nil }})
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	for _, def := range []*sdk.Agent{cfg.Root, cfg.Root.Subagents[0]} {
		var shell tool.Tool
		for _, item := range def.Tools {
			if item.Definition().Name == "bash" {
				shell = item
			}
		}
		if shell == nil {
			t.Fatal("missing shell")
		}
		raw, _ := json.Marshal(map[string]string{"command": `printf '%s|%s' "$ZENLOOP_ALLOWED" "$ZENLOOP_OTHER"`})
		text, err := shell.Execute(tool.Context{Context: t.Context(), Files: files}, raw)
		if err != nil {
			t.Fatal(err)
		}
		var out builtin.ShellOutput
		if err := json.Unmarshal(text.Data, &out); err != nil {
			t.Fatal(err)
		}
		if out.Stdout != "visible|also-visible" {
			t.Fatalf("%s environment: %q", def.Name, out.Stdout)
		}
	}
}

func TestBackgroundShellInheritsProcessEnvironment(t *testing.T) {
	t.Setenv("ZENLOOP_ALLOWED", "visible")
	t.Setenv("OPENAI_API_KEY", "private")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	session, err := codeyaml.NewSession(ctx, codeyaml.SessionConfig{WorkingDir: t.TempDir(), Model: harnessModel(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	job, err := session.StartTool("bash", json.RawMessage(`{"command":"printf '%s|%s' \"$ZENLOOP_ALLOWED\" \"$OPENAI_API_KEY\""}`))
	if err != nil {
		t.Fatal(err)
	}
	text, err := job.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out builtin.ShellOutput
	if err = json.Unmarshal([]byte(text.Data), &out); err != nil {
		t.Fatal(err)
	}
	if out.Stdout != "visible|private" {
		t.Fatalf("background environment=%q", out.Stdout)
	}
	if err = session.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}
