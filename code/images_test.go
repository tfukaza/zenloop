package code_test

import (
	"context"
	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"github.com/tfukaza/zenloop/sdk/tool"
	"testing"
	"time"
)

func TestImagesDefaultToolSelection(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		tools   *[]string
		want    bool
	}{{"off", false, nil, false}, {"on", true, nil, true}, {"explicit", true, new([]string{"read"}), false}} {
		t.Run(tc.name, func(t *testing.T) {
			setup, err := code.BindSession(t.Context(), code.Config{Root: agentrecipe.AgentConfigUpdate{Images: &tc.enabled, Tools: tc.tools, Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: t.TempDir(), Model: &apiModel{}})
			if err != nil {
				t.Fatal(err)
			}
			if setup.Root.Parameters.Images != tc.enabled || setup.Root.Capabilities.Tools["view_image"] != tc.want {
				t.Fatalf("images=%v view_image=%v", setup.Root.Parameters.Images, setup.Root.Capabilities.Tools["view_image"])
			}
		})
	}
}

func TestImagesDefaultSelectionTracksRuntimeToggle(t *testing.T) {
	setup, err := code.BindSession(t.Context(), code.Config{Root: agentrecipe.AgentConfigUpdate{Execution: map[string]agentrecipe.ExecutionOverrides{"view_image": {Timeout: new(3 * time.Second)}}, Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: t.TempDir(), Model: &apiModel{}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := sdk.NewSession(t.Context(), setup.Root, setup.Config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	for _, enabled := range []bool{true, false, true} {
		op, err := code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Images: &enabled}, code.Bindings{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if s.Capabilities().Tools["view_image"] != enabled {
			t.Fatalf("enabled=%v capability=%v", enabled, s.Capabilities().Tools["view_image"])
		}
	}
	op, err := code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Capabilities: sdk.CapabilityUpdate{Tools: map[string]bool{"view_image": false}}}, code.Bindings{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = op.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, registered := range s.Definition().Tools {
		if registered.Definition().Name == "view_image" && tool.Execution(registered).Timeout != 3*time.Second {
			t.Fatal("image execution timeout lost after capability update")
		}
	}
	for _, enabled := range []bool{false, true} {
		op, err := code.ApplyAgentConfig(t.Context(), s, agentrecipe.AgentConfigUpdate{Images: &enabled}, code.Bindings{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = op.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if s.Capabilities().Tools["view_image"] {
			t.Fatal("explicit capability denial lost after image toggle")
		}
	}

}
