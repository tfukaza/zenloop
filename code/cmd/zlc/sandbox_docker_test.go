//go:build zenloop_sandbox_docker

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
)

// TestCLIDockerHelper is a protocol fixture, not an isolation implementation.
func TestCLIDockerHelper(t *testing.T) {
	dir := os.Getenv("ZENLOOP_CLI_DOCKER_HELPER")
	if dir == "" {
		return
	}
	var args []string
	for i, arg := range os.Args {
		if arg == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	if len(args) >= 4 && args[0] == "--host" {
		args = args[4:]
	}
	if len(args) == 0 {
		os.Exit(2)
	}
	log, err := os.OpenFile(filepath.Join(dir, "log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		os.Exit(2)
	}
	line, _ := json.Marshal(args)
	_, _ = log.Write(append(line, '\n'))
	_ = log.Close()
	switch args[0] {
	case "context":
		fmt.Print("unix:///tmp/cli-fixture.sock")
	case "info":
		fmt.Print(`{"MemoryLimit":true,"SwapLimit":true,"CpuCfsPeriod":true,"CpuCfsQuota":true,"PidsLimit":true,"SecurityOptions":["name=seccomp,profile=builtin"]}`)
	case "image":
		fmt.Print("sha256:" + strings.Repeat("a", 64))
	case "create":
	case "start":
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, filepath.Join(dir, "runner"))
		command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
		if command.Run() != nil {
			os.Exit(2)
		}
	case "rm":
	default:
		os.Exit(2)
	}
	os.Exit(0)
}

func TestCLIExplicitDockerAdapter(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("Python 3 is required")
	}
	dir, err := os.MkdirTemp("", "zl-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	build := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(dir, "runner"), "../../../sdk/tool/sandbox/internal/runnercmd")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build sandbox fixture: %v\n%s", err, output)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	script := "#!/bin/sh\nZENLOOP_CLI_DOCKER_HELPER=" + quote(dir) + " exec " + quote(binary) + " -test.run='^TestCLIDockerHelper$' -- \"$@\"\n"
	if err = os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_HOST", "unix:///tmp/cli-fixture.sock")
	t.Setenv("DOCKER_CONTEXT", "")
	step := 0
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		return fakeModel(func(_ context.Context, r model.Request) (model.Response, error) {
			step++
			if step == 1 {
				if r.Tools().Len() != 1 || r.Tools().At(0).Name() != "execute_code" {
					return model.Response{}, errors.New("incorrect selected tools")
				}
				return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "script", Name: "execute_code", Arguments: json.RawMessage(`{"code":"print('explicit adapter')"}`)})}}), StopReason: model.ToolCalls}, nil
			}
			if step != 2 || r.Messages().Len() != 3 || r.Messages().At(2).ToolResults().Len() != 1 {
				return model.Response{}, errors.New("unexpected tool history")
			}
			result := r.Messages().At(2).ToolResults().At(0)
			var out builtin.ShellOutput
			if result.HasError() || result.Data().Decode(&out) != nil || out.Stdout != "explicit adapter\n" || out.ExitCode != 0 || out.Stderr != "" {
				return model.Response{}, fmt.Errorf("incorrect sandbox result: %+v", result)
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
		}), nil
	}})
	var stdout, stderr bytes.Buffer
	err = run(ctx, []string{"--model", "test", "--cwd", t.TempDir(), "--prompt", "test", "--sandbox", "docker", "--sandbox-image", "fixture", "--tool", "execute_code"}, strings.NewReader(""), &stdout, &stderr)
	if err != nil || step != 2 || stdout.String() != "done\n" {
		t.Fatalf("stdout=%s err=%v calls=%d", &stdout, err, step)
	}
	log, err := os.ReadFile(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), `["create",`) || !strings.Contains(string(log), `["rm","--force",`) {
		t.Fatalf("lifecycle missing: %s", log)
	}
}

func TestCLIDockerHelpAndMissingImage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), []string{"--help"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "compiled backends: docker") {
		t.Fatalf("incorrect sandbox help: %s", stdout.String())
	}
	trapDir := t.TempDir()
	marker := filepath.Join(trapDir, "runtime-called")
	for _, name := range []string{"docker", "podman"} {
		script := "#!/bin/sh\nprintf called > '" + strings.ReplaceAll(marker, "'", "'\"'\"'") + "'\nexit 97\n"
		if err := os.WriteFile(filepath.Join(trapDir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", trapDir)
	binds := 0
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		binds++
		return nil, errors.New("unexpected model binding")
	}})
	err := run(t.Context(), []string{"--model", "test", "--cwd", t.TempDir(), "--prompt", "test", "--sandbox", "docker"}, strings.NewReader(""), &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "image is required") || binds != 0 {
		t.Fatalf("missing-image validation: err=%v binds=%d", err, binds)
	}
	if _, err = os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("runtime invoked during validation: %v", err)
	}
}
