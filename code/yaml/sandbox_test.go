package yaml_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// harnessBackend records binding and workspace selection without duplicating transport.
var errHarnessBackend = errors.New("harness backend reached")

type harnessBackend struct {
	starts    atomic.Int32
	directory string
}

func (b *harnessBackend) Start(_ context.Context, dir string) (sandbox.Process, error) {
	if dir != b.directory {
		return nil, errors.New("incorrect workspace")
	}
	b.starts.Add(1)
	return nil, errHarnessBackend
}

func TestSandboxBindingAcrossDefinitions(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: example}\ntools: [bash, execute_code]\nsubagents: [child]\n")
	writeHarnessFile(t, dir, ".zenloop/agents/child.md", "---\nname: child\ndescription: Child\ntools: [bash, execute_code]\nsubagents: []\n---\nHelp.")
	recorder := &modelRecorder{}
	backend := &harnessBackend{directory: dir}
	executor, err := sandbox.New(sandbox.Config{Backend: backend})
	if err != nil {
		t.Fatal(err)
	}
	config := codeyaml.SessionConfig{WorkingDir: dir, Sandbox: executor, ResolveModel: recorder.factory, RootOverrides: rootModelOverride("example")}
	loaded, err := loadEffectiveSession(t, ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if backend.starts.Load() != 0 {
		t.Fatal("construction started backend")
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	for _, definition := range []*sdk.Agent{loaded.Root, loaded.Root.Subagents[0]} {
		for _, selected := range definition.Tools {
			args := json.RawMessage(`{"command":"ignored"}`)
			if selected.Definition().Name == "execute_code" {
				args = json.RawMessage(`{"code":"ignored"}`)
			}
			data, err := selected.Execute(tool.Context{Context: ctx, Files: files}, args)
			if !errors.Is(err, errHarnessBackend) || len(data.Data) != 0 {
				t.Fatalf("%v: %v %v", definition.Name, data, err)
			}
		}
	}
	if backend.starts.Load() != 4 {
		t.Fatalf("backend starts=%d", backend.starts.Load())
	}
	config.Sandbox = nil
	if _, err := loadEffectiveSession(t, ctx, config); err == nil {
		t.Fatal("execute_code accepted without sandbox")
	}
	config.Sandbox = executor
	config.Model = harnessModel(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})
	session, err := codeyaml.NewSession(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.WithoutCancel(ctx))
	op, err := reloadForTest(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	task, err := op.Wait(ctx)
	if err == nil && task == nil {
		err = session.Start("Continue with the updated configuration.")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	run, err := session.StartTool("bash", json.RawMessage(`{"command":"ignored"}`))
	if err != nil {
		t.Fatal(err)
	}
	data, err := run.Wait(ctx)
	if !errors.Is(err, errHarnessBackend) || len(data.Data) != 0 || backend.starts.Load() != 5 {
		t.Fatalf("reload: data=%v err=%v starts=%d", data, err, backend.starts.Load())
	}
}

func TestHarnessSandboxIsOffByDefault(t *testing.T) {
	dir := t.TempDir()
	trapDir := t.TempDir()
	marker := filepath.Join(trapDir, "invoked")
	for _, name := range []string{"docker", "podman"} {
		script := "#!/bin/sh\nprintf called >> '" + strings.ReplaceAll(marker, "'", "'\"'\"'") + "'\nexit 97\n"
		if err := os.WriteFile(filepath.Join(trapDir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", trapDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_HOST", "unix:///invalid/should-not-be-used.sock")
	recorder := &modelRecorder{}
	loaded, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: recorder.factory, RootOverrides: rootModelOverride("example")})
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	found := false
	for _, selected := range loaded.Root.Tools {
		if selected.Definition().Name == "execute_code" {
			t.Fatal("execute_code enabled by default")
		}
		if selected.Definition().Name != "bash" {
			continue
		}
		found = true
		data, err := selected.Execute(tool.Context{Context: t.Context(), Files: files}, json.RawMessage(`{"command":"printf default-host"}`))
		var out builtin.ShellOutput
		if err != nil || json.Unmarshal(data.Data, &out) != nil || out.Stdout != "default-host" || out.ExitCode != 0 {
			t.Fatalf("data=%v err=%v", data, err)
		}
	}
	if !found {
		t.Fatal("default shell missing")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("container executable invoked: %v", err)
	}
}
