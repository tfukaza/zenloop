package yaml

import (
	"context"
	"fmt"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
)

func configPointer[T any](value T) *T { return &value }

func parseAgentOverrides(text string) (agentrecipe.AgentConfigUpdate, error) {
	var out agentrecipe.AgentConfigUpdate
	err := parseConfig(text, &out)
	return out, err
}

func TestCodingToolSelectionCutover(t *testing.T) {
	for _, old := range []string{"read_file", "write_file", "shell", "grep"} {
		for _, source := range []string{"tools: [" + old + "]\n", "execution:\n  " + old + ": {mode: foreground-only, lifetime: session}\n"} {
			parsed, err := parseAgentOverrides(source)
			if err == nil {
				_, err = code.BindSession(t.Context(), code.Config{Root: parsed}, code.Bindings{Model: connectionTestModel{}})
			}
			if err == nil {
				t.Fatalf("old selection accepted: %s", source)
			}
		}
	}
	parsed, err := parseAgentOverrides("tools: [read, write, edit, bash, search, glob]\nexecution:\n  bash: {mode: model-choice, lifetime: session}\n")
	if err != nil {
		t.Fatal(err)
	}
	effective, err := code.ResolveAgentConfig(code.DefaultAgentConfig(), parsed)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(effective.Tools, []string{"read", "write", "edit", "bash", "search", "glob"}) {
		t.Fatalf("tools=%v", effective.Tools)
	}
}

func TestStrictYAML(t *testing.T) {
	for name, text := range map[string]string{
		"unknown":              "mystery: true\n",
		"nested unknown":       "model:\n  mystery: true\n",
		"duplicate":            "tools: []\ntools: []\n",
		"nested duplicate":     "limits:\n  max_model_calls: 1\n  max_model_calls: 2\n",
		"null":                 "tools: null\n",
		"nested null":          "model:\n  id: null\n",
		"null list entry":      "skills: [null]\n",
		"second document":      "name: first\n---\nname: second\n",
		"empty document":       "",
		"not mapping":          "[read]\n",
		"nonstring key":        "1: value\n",
		"duration":             "limits:\n  model_timeout: eventually\n",
		"numeric duration":     "limits:\n  tool_timeout: 123\n",
		"cyclic alias":         "tools: &tools [*tools]\n",
		"aliased null":         "name: &name null\nsystem_prompt: *name\n",
		"defaults section":     "defaults: {tools: []}\n",
		"working directory":    "working_dir: project\n",
		"transcript directory": "transcript_dir: logs\n",
		"skill directories":    "skill_dirs: [skills]\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseAgentOverrides(text); err == nil {
				t.Fatal("invalid YAML accepted")
			}
		})
	}
}

func TestSharedYAMLAlias(t *testing.T) {
	loaded, err := parseAgentOverrides("name: &name worker\nsystem_prompt: *name\n")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Name == nil || loaded.SystemPrompt == nil || *loaded.Name != "worker" || *loaded.SystemPrompt != "worker" {
		t.Fatalf("shared alias changed values: %#v", loaded)
	}
}

// TestYAMLAliasExpansion isolates the document so a validation regression cannot
// leave an exponentially expanding decoder behind in the main test process.
func TestYAMLAliasExpansion(t *testing.T) {
	const fixtureEnv = "ZENLOOP_TEST_YAML_ALIAS_FIXTURE"
	if path := os.Getenv(fixtureEnv); path != "" {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseAgentOverrides(string(text)); err == nil {
			t.Fatal("invalid alias document accepted")
		}
		return
	}
	var document strings.Builder
	document.WriteString("base: &n0 [value]\n")
	for i := 1; i <= 35; i++ {
		fmt.Fprintf(&document, "n%d: &n%d [*n%d, *n%d]\n", i, i, i-1, i-1)
	}
	path := filepath.Join(t.TempDir(), "alias.yaml")
	if err := os.WriteFile(path, []byte(document.String()), 0600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestYAMLAliasExpansion$")
	cmd.Env = append(os.Environ(), fixtureEnv+"="+path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("alias validation failed or exceeded deadline: %v\n%s", err, output)
	}
}

func TestPresenceMergeAndOwnership(t *testing.T) {
	file, err := parseAgentOverrides(`name: example
model:
  client: fake
  id: selected
  max_output_tokens: 99
system_prompt: baseline prompt
tools: [read, bash]
skills: [review]
subagents: [tester]
limits:
  max_model_calls: 8
  model_timeout: 3s
`)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := code.ResolveAgentConfig(code.DefaultAgentConfig(), file)
	if err != nil {
		t.Fatal(err)
	}
	supplied := []string{"write"}
	overrides := agentrecipe.AgentConfigUpdate{
		Model:        agentrecipe.ModelOverrides{ID: configPointer("root-model"), MaxOutputTokens: configPointer(4096)},
		SystemPrompt: configPointer(""), Tools: &supplied, Skills: configPointer([]string{}), Subagents: configPointer([]string{}),
		Limits: agentrecipe.LimitsOverrides{ToolTimeout: configPointer(7 * time.Second)},
	}
	effective, err := code.ResolveAgentConfig(baseline, overrides)
	if err != nil {
		t.Fatal(err)
	}
	if effective.Name != "example" || effective.SystemPrompt != "" || effective.Model.Client != "fake" || effective.Model.ID != "root-model" || effective.Model.MaxOutputTokens != 4096 {
		t.Fatalf("incorrect merge: %#v", effective)
	}
	if effective.Limits.MaxModelCalls != 8 || effective.Limits.ModelTimeout != 3*time.Second || effective.Limits.ToolTimeout != 7*time.Second || effective.Limits.MaxConcurrentTools != 4 {
		t.Fatalf("limits: %#v", effective.Limits)
	}
	supplied[0] = "bash"
	(*file.Tools)[0] = "write"
	(*file.Skills)[0] = "changed"
	(*file.Subagents)[0] = "changed"
	if !reflect.DeepEqual(effective.Tools, []string{"write"}) || len(effective.Skills) != 0 || len(effective.Subagents) != 0 {
		t.Fatalf("list merge or ownership: %#v", effective)
	}
	copied, err := code.ResolveAgentConfig(baseline)
	if err != nil {
		t.Fatal(err)
	}
	baseline.Tools[0] = "bash"
	baseline.Skills[0] = "changed"
	baseline.Subagents[0] = "changed"
	if !reflect.DeepEqual(copied.Tools, []string{"read", "bash"}) || !reflect.DeepEqual(copied.Skills, []string{"review"}) || !reflect.DeepEqual(copied.Subagents, []string{"tester"}) {
		t.Fatalf("resolved lists alias source: %#v", copied)
	}
}

func TestInvalidEffectiveSettings(t *testing.T) {
	for name, override := range map[string]agentrecipe.AgentConfigUpdate{
		"zero calls":            {Limits: agentrecipe.LimitsOverrides{MaxModelCalls: configPointer(0)}},
		"negative calls":        {Limits: agentrecipe.LimitsOverrides{MaxModelCalls: configPointer(-1)}},
		"negative concurrency":  {Limits: agentrecipe.LimitsOverrides{MaxConcurrentTools: configPointer(-1)}},
		"zero model timeout":    {Limits: agentrecipe.LimitsOverrides{ModelTimeout: configPointer(time.Duration(0))}},
		"negative tool timeout": {Limits: agentrecipe.LimitsOverrides{ToolTimeout: configPointer(-time.Second)}},
		"zero output":           {Model: agentrecipe.ModelOverrides{MaxOutputTokens: configPointer(0)}},
		"unknown tool":          {Tools: configPointer([]string{"load_skill"})},
		"duplicate tool":        {Tools: configPointer([]string{"bash", "bash"})},
		"blank skill":           {Skills: configPointer([]string{" "})},
		"duplicate skill":       {Skills: configPointer([]string{"review", "review"})},
		"blank subagent":        {Subagents: configPointer([]string{""})},
		"duplicate subagent":    {Subagents: configPointer([]string{"reviewer", "reviewer"})},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := code.BindSession(t.Context(), code.Config{Root: override}, code.Bindings{Model: connectionTestModel{}}); err == nil {
				t.Fatal("invalid effective configuration accepted")
			}
		})
	}
}

func TestHarnessSettingsDefaults(t *testing.T) {
	defaults := code.DefaultAgentConfig()
	if !reflect.DeepEqual(defaults.Tools, []string{"read", "write", "edit", "bash", "search", "glob"}) || len(defaults.Skills) != 0 || len(defaults.Subagents) != 0 {
		t.Fatalf("unexpected default selections: %+v", defaults)
	}
	if defaults.Model.Client != "" || defaults.Model.ID != "" || defaults.Model.MaxOutputTokens != 4096 {
		t.Fatalf("model defaults: %+v", defaults.Model)
	}
	if defaults.Limits.MaxModelCalls != 32 || defaults.Limits.MaxConcurrentTools != 4 || defaults.Limits.ModelTimeout != 120*time.Second || defaults.Limits.ToolTimeout != 60*time.Second {
		t.Fatalf("execution defaults: %+v", defaults.Limits)
	}
	defaults.Tools[0] = "changed"
	if code.DefaultAgentConfig().Tools[0] != "read" {
		t.Fatal("default selection slices shared across sessions")
	}
}

func TestAgentFilePromptAndInheritance(t *testing.T) {
	const header = "name: reviewer\ndescription: Reviews code\n"
	for _, tc := range []struct{ name, body string }{
		{"body", "\nReview carefully.\n"},
		{"blank", " \t\n"},
		{"empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := agentrecipe.LoadMarkdown(strings.NewReader("---\n" + header + "---\n" + tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(tc.body) == "" {
				if parsed.SystemPrompt != nil {
					t.Fatal("blank body overrides baseline")
				}
			} else if parsed.SystemPrompt == nil || *parsed.SystemPrompt != tc.body {
				t.Fatalf("body changed: %#v", parsed.SystemPrompt)
			}
			baseline := code.DefaultAgentConfig()
			baseline.SystemPrompt = "baseline"
			got, err := code.ResolveAgentConfig(baseline, parsed)
			if err != nil {
				t.Fatal(err)
			}
			want := tc.body
			if strings.TrimSpace(tc.body) == "" {
				want = "baseline"
			}
			if got.Name != "reviewer" || got.Description != "Reviews code" || got.SystemPrompt != want {
				t.Fatalf("resolved agent: %+v", got)
			}
		})
	}
	parsed, err := agentrecipe.LoadMarkdown(strings.NewReader("---\r\nname: reviewer\r\ndescription: Reviews code\r\n---\r\nBody\r\n"))
	if err != nil || parsed.SystemPrompt == nil || *parsed.SystemPrompt != "Body\r\n" {
		t.Fatalf("CRLF prompt: %#v, %v", parsed.SystemPrompt, err)
	}
}

func TestAgentFileErrors(t *testing.T) {
	for name, text := range map[string]string{
		"missing frontmatter":    "name: reviewer\ndescription: Review\n",
		"leading line":           "\n---\nname: reviewer\ndescription: Review\n---\n",
		"unclosed":               "---\nname: reviewer\ndescription: Review\n",
		"opening delimiter only": "---",
		"missing name":           "---\ndescription: Review\n---\n",
		"blank name":             "---\nname: ' '\ndescription: Review\n---\n",
		"missing description":    "---\nname: reviewer\n---\n",
		"blank description":      "---\nname: reviewer\ndescription: ''\n---\n",
		"unknown field":          "---\nname: reviewer\ndescription: Review\nmode: task\n---\n",
		"frontmatter prompt":     "---\nname: reviewer\ndescription: Review\nsystem_prompt: ''\n---\nBody",
		"second document":        "---\nname: reviewer\n...\nname: other\ndescription: Review\n---\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := agentrecipe.LoadMarkdown(strings.NewReader(text)); err == nil {
				t.Fatal("invalid file accepted")
			}
		})
	}
}

func TestAgentFrontmatterBound(t *testing.T) {
	prefix := "name: reviewer\ndescription: Reviews code\n"
	front := prefix + "#" + strings.Repeat("x", (64<<10)-len(prefix)-2) + "\n"
	if _, err := agentrecipe.LoadMarkdown(strings.NewReader("---\n" + front + "---\nBody")); err != nil {
		t.Fatalf("exact limit rejected: %v", err)
	}
	oversized := strings.TrimSuffix(front, "\n") + "x\n"
	if _, err := agentrecipe.LoadMarkdown(strings.NewReader("---\n" + oversized + "---\nBody")); err == nil {
		t.Fatal("oversized valid frontmatter accepted")
	}
}

func TestDefaultCodingPrompt(t *testing.T) {
	const expected = `You are Zenloop, a coding agent.
Focus on implementing, debugging, reviewing, and explaining code.
Inspect relevant code and project instructions before making changes.
Make the smallest clear change that satisfies the user's request.
Avoid unrelated changes and unrequested features.
Use available tools and run relevant checks when practical.
Report what changed, what you verified, and any remaining limitations.`
	if code.DefaultSystemPrompt != expected || code.DefaultAgentConfig().SystemPrompt != expected {
		t.Fatalf("unexpected default coding prompt: %q", code.DefaultAgentConfig().SystemPrompt)
	}
	if len(strings.Split(code.DefaultSystemPrompt, "\n")) > 100 {
		t.Fatal("default prompt exceeds 100 lines")
	}
}
