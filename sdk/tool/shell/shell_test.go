package shell_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func args(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func TestShellOutputAndFailure(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix shell")
	}
	dir := t.TempDir()
	s := shell.Shell{MaxOutputBytes: 4}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tc := tooltest.Context(t, dir)
	tc.Context = ctx
	text, err := s.Execute(tc, args(map[string]string{"command": "printf 123456; printf abcdef >&2; exit 7"}))
	if err == nil {
		t.Fatal("exit failure not reported")
	}
	var out shell.ShellOutput
	if err := json.Unmarshal([]byte(text.Data), &out); err != nil {
		t.Fatal(err)
	}
	if out.Stdout != "1234" || out.Stderr != "abcd" || out.ExitCode != 7 || !out.StdoutTruncated || !out.StderrTruncated {
		t.Fatalf("output: %+v", out)
	}
	text, err = s.Execute(tc, args(map[string]string{"command": "dd if=/dev/zero bs=1024 count=256 2>/dev/null; printf drained > marker"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(text.Data), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Stdout) != 4 || !out.StdoutTruncated {
		t.Fatalf("capture not bounded: %+v", out)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "marker")); err != nil || string(data) != "drained" {
		t.Fatalf("output was not drained: %s %v", data, err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := (shell.Shell{}).Execute(tc, args(map[string]string{"command": "printf forbidden > marker-cwd", "cwd": "sub"})); err == nil {
		t.Fatal("removed cwd argument accepted")
	}
	for _, name := range []string{"marker-cwd", "sub/marker-cwd"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatal("invalid arguments ran shell")
		}
	}
	text, err = (shell.Shell{}).Execute(tc, args(map[string]string{"command": "pwd"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(text.Data), &out); err != nil {
		t.Fatal(err)
	}
	actual, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	printedPath, err := filepath.EvalSymlinks(strings.TrimSpace(out.Stdout))
	if err != nil {
		t.Fatal(err)
	}
	if printedPath != actual {
		t.Fatalf("cwd: %q, want %q", out.Stdout, actual)
	}
}

func TestBashSyntaxAndMissingExecutable(t *testing.T) {
	if dir := os.Getenv("ZENLOOP_TEST_MISSING_BASH_DIR"); dir != "" {
		if err := os.Setenv("PATH", dir); err != nil {
			t.Fatal(err)
		}
		data, err := (shell.Shell{}).Execute(tooltest.Context(t, dir), args(map[string]any{"command": "printf ran > marker"}))
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "bash") {
			t.Fatalf("missing Bash: data=%v error=%v", data, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "marker")); !os.IsNotExist(err) {
			t.Fatalf("fallback ran: %v", err)
		}
		return
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("Bash unavailable")
	}
	data, err := (shell.Shell{}).Execute(tooltest.Context(t, t.TempDir()), args(map[string]any{"command": "items=(one two); [[ ${#items[@]} -eq 2 ]] && printf '%s' \"${items[1]}\""}))
	if err != nil {
		t.Fatal(err)
	}
	var out shell.ShellOutput
	if err := json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Stdout != "two" || out.Stderr != "" || out.ExitCode != 0 {
		t.Fatalf("Bash result: %+v", out)
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBashSyntaxAndMissingExecutable$")
	cmd.Env = append(os.Environ(), "ZENLOOP_TEST_MISSING_BASH_DIR="+dir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("missing Bash subprocess: %v\n%s", err, output)
	}
}

func TestShellInheritsProcessEnvironment(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("Bash unavailable")
	}
	t.Setenv("ZENLOOP_TEST_MARKER", "visible-marker")
	t.Setenv("OPENAI_API_KEY", "fixture-key")
	result, err := (shell.Shell{}).Execute(tooltest.Context(t, t.TempDir()), args(map[string]string{"command": `printf '%s|%s' "$ZENLOOP_TEST_MARKER" "$OPENAI_API_KEY"; export ZENLOOP_TEST_MARKER=child`}))
	if err != nil {
		t.Fatal(err)
	}
	var out shell.ShellOutput
	if err := json.Unmarshal(result.Data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Stdout != "visible-marker|fixture-key" {
		t.Fatalf("environment: %q", out.Stdout)
	}
	if os.Getenv("ZENLOOP_TEST_MARKER") != "visible-marker" {
		t.Fatal("parent environment changed")
	}
}
