package sandbox

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestRunnerUsesBash(t *testing.T) {
	missing := os.Getenv("ZENLOOP_TEST_RUNNER_MISSING_BASH")
	if missing != "" {
		if err := os.Setenv("PATH", missing); err != nil {
			t.Fatal(err)
		}
	} else if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("Bash unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	e, err := New(Config{Backend: runnerBackend{t: t}})
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	command := `items=(one two); [[ ${#items[@]} -eq 2 ]] && printf '%s' "${items[1]}"`
	if missing != "" {
		command = "printf ran > '" + strings.ReplaceAll(filepath.Join(missing, "marker"), "'", "'\"'\"'") + "'"
	}
	input, _ := json.Marshal(map[string]any{"command": command})
	data, err := e.ShellTool().Execute(tool.Context{Context: ctx, Files: files}, input)
	if missing != "" {
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "bash") {
			t.Fatalf("missing runner Bash: data=%v err=%v", data, err)
		}
		if _, err := os.Stat(filepath.Join(missing, "marker")); !os.IsNotExist(err) {
			t.Fatalf("fallback command ran: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	var out builtin.ShellOutput
	if err := json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Stdout != "two" || out.Stderr != "" || out.ExitCode != 0 {
		t.Fatalf("runner used a different bash: %+v", out)
	}
	subCtx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	cmd := exec.CommandContext(subCtx, os.Args[0], "-test.run=^TestRunnerUsesBash$")
	cmd.Env = append(os.Environ(), "ZENLOOP_TEST_RUNNER_MISSING_BASH="+t.TempDir())
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("missing runner Bash subprocess: %v\n%v", err, output)
	}
}
