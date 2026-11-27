package builtin_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/builtin"
)

func TestBashSyntaxAndMissingExecutable(t *testing.T) {
	if dir := os.Getenv("ZENLOOP_TEST_MISSING_BASH_DIR"); dir != "" {
		if err := os.Setenv("PATH", dir); err != nil {
			t.Fatal(err)
		}
		data, err := (builtin.Shell{}).Execute(toolContext(t, dir), args(map[string]any{"command": "printf ran > marker"}))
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
	data, err := (builtin.Shell{}).Execute(toolContext(t, t.TempDir()), args(map[string]any{"command": "items=(one two); [[ ${#items[@]} -eq 2 ]] && printf '%s' \"${items[1]}\""}))
	if err != nil {
		t.Fatal(err)
	}
	var out builtin.ShellOutput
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
