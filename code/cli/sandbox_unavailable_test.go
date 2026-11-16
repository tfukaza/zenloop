//go:build !zenloop_sandbox_docker

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
)

func TestCLIUncompiledSandboxFailsBeforeModelBinding(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "docker-called")
	script := "#!/bin/sh\nprintf called > '" + strings.ReplaceAll(marker, "'", "'\"'\"'") + "'\nexit 97\n"
	for _, name := range []string{"docker", "podman"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	binds := 0
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		binds++
		return nil, errors.New("unexpected model binding")
	}})
	var stdout, stderr bytes.Buffer
	err := run(t.Context(), []string{"--model", "test", "--cwd", dir, "--prompt", "test", "--sandbox", "docker", "--sandbox-image", "fixture"}, strings.NewReader(""), &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "docker") || !strings.Contains(err.Error(), "not compiled") || !strings.Contains(err.Error(), "zenloop_sandbox_docker") {
		t.Fatalf("missing actionable adapter error: %v", err)
	}
	if binds != 0 {
		t.Fatalf("model bindings=%d", binds)
	}
	if _, err = os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Docker invoked: %v", err)
	}
}

func TestCLIHelpWithoutSandboxAdapters(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(), []string{"--help"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "compiled backends: none") {
		t.Fatalf("incorrect sandbox help: %s", stdout.String())
	}
}
