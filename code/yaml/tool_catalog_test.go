package yaml_test

import (
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"reflect"
	"strings"
	"testing"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
)

func TestToolCatalogNamesAndConstruction(t *testing.T) {
	want := []string{"bash", "cancel_background", "edit", "execute_code", "fork_agent", "glob", "list_background", "read", "search", "view_image", "wait_agent", "wait_tool", "write"}
	names := code.ToolNames()
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("tool names=%v", names)
	}
	names[0] = "caller mutation"
	if !reflect.DeepEqual(code.ToolNames(), want) {
		t.Fatal("tool catalog names alias caller storage")
	}
	backend := &harnessBackend{}
	executor, err := sandbox.New(sandbox.Config{Backend: backend})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{
		WorkingDir: t.TempDir(), Model: harnessModel(nil), Sandbox: executor,
		RootOverrides: agentrecipe.AgentConfigUpdate{Tools: &want},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(toolNames(loaded.Root), want) {
		t.Fatalf("bound tools=%v", toolNames(loaded.Root))
	}
	if _, err := tool.NewRegistry(loaded.Root.Tools); err != nil {
		t.Fatalf("catalog contains invalid tool schemas: %v", err)
	}
	if backend.starts.Load() != 0 {
		t.Fatal("catalog construction started the sandbox")
	}
}

func TestToolCatalogEnforcesForegroundControls(t *testing.T) {
	for _, name := range []string{"wait_tool", "wait_agent", "list_background", "cancel_background"} {
		t.Run(name, func(t *testing.T) {
			_, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{
				WorkingDir: t.TempDir(), Model: harnessModel(nil),
				RootOverrides: agentrecipe.AgentConfigUpdate{
					Tools:     new([]string{name}),
					Execution: map[string]agentrecipe.ExecutionOverrides{name: {Mode: new("model-choice")}},
				},
			})
			if err == nil || !strings.Contains(err.Error(), "must run in the foreground") {
				t.Fatalf("background control %q: %v", name, err)
			}
		})
	}
}
