package yaml_test

import (
	"strings"
	"testing"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"
)

func TestProjectLayout(t *testing.T) {
	t.Run("YAML agent", func(t *testing.T) {
		dir := t.TempDir()
		writeHarnessFile(t, dir, ".agent/notes", "unrelated")
		writeHarnessFile(t, dir, ".zenloop/agents/reviewer.yaml", "version: 1\nkind: Agent\nname: reviewer\nsystem_prompt: Review carefully.\n")
		cfg, err := codeyaml.Load(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		got := cfg.Agents["reviewer"].SystemPrompt
		if got == nil || *got != "Review carefully." {
			t.Fatalf("reviewer prompt = %v", got)
		}
	})
	for _, tc := range []struct{ old, destination string }{
		{".agent/config.yaml", ".zenloop/config.yaml"},
		{".agent/subagent/review.md", ".zenloop/agents"},
		{".agent/docs/guide.md", ".zenloop/docs"},
		{".agent/skills/review/SKILL.md", ".agents/skills"},
	} {
		t.Run(tc.old, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", "root: {}\n")
			writeHarnessFile(t, dir, tc.old, "legacy")
			_, err := codeyaml.LoadClientDefinitions(t.Context(), dir)
			if err == nil || !strings.Contains(err.Error(), ".agent/") || !strings.Contains(err.Error(), tc.destination) {
				t.Fatalf("expected migration guidance for %s, got %v", tc.old, err)
			}
		})
	}
}
