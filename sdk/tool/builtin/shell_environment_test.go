package builtin_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool/builtin"
)

func TestShellInheritsProcessEnvironment(t *testing.T) {
	t.Setenv("ZENLOOP_TEST_MARKER", "visible-marker")
	t.Setenv("OPENAI_API_KEY", "fixture-key")
	result, err := (builtin.Shell{}).Execute(toolContext(t, t.TempDir()), args(map[string]string{"command": `printf '%s|%s' "$ZENLOOP_TEST_MARKER" "$OPENAI_API_KEY"; export ZENLOOP_TEST_MARKER=child`}))
	if err != nil {
		t.Fatal(err)
	}
	var out builtin.ShellOutput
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
