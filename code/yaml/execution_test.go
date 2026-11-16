package yaml

import (
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
)

func TestExecutionSettingsInheritanceAndOwnership(t *testing.T) {
	input, err := parseAgentOverrides("execution:\n  bash:\n    mode: model-choice\n    lifetime: task\n    timeout: 15m\n")
	if err != nil {
		t.Fatal(err)
	}
	base, err := code.ResolveAgentConfig(code.DefaultAgentConfig(), input)
	if err != nil {
		t.Fatal(err)
	}
	child, err := parseAgentOverrides("tools: [read]\nexecution:\n  bash:\n    mode: background-only\n")
	if err != nil {
		t.Fatal(err)
	}
	selected, err := code.ResolveAgentConfig(base, child)
	if err != nil {
		t.Fatal(err)
	}
	policy := selected.Execution["bash"]
	if policy.Mode != "background-only" || policy.Lifetime != "task" || policy.Timeout != 15*time.Minute {
		t.Fatalf("policy: %+v", policy)
	}
	*input.Execution["bash"].Lifetime = "session"
	base.Execution["bash"] = code.ExecutionDefinition{}
	if selected.Execution["bash"] != policy {
		t.Fatal("execution policy aliases input")
	}
}

func TestInvalidExecutionSettings(t *testing.T) {
	for name, text := range map[string]string{
		"mode":               "execution: {bash: {mode: parallel}}",
		"lifetime":           "execution: {bash: {lifetime: forever}}",
		"timeout":            "execution: {bash: {timeout: -1s}}",
		"unknown tool":       "execution: {unknown: {mode: foreground-only}}",
		"control background": "execution: {wait_tool: {mode: model-choice}}",
		"unknown option":     "execution: {bash: {speed: fast}}",
	} {
		t.Run(name, func(t *testing.T) {
			o, err := parseAgentOverrides(text)
			if err == nil {
				_, err = code.BindSession(t.Context(), code.Config{Root: o}, code.Bindings{Model: connectionTestModel{}})
			}
			if err == nil {
				t.Fatal("invalid execution policy accepted")
			}
		})
	}
}

func TestZeroExecutionTimeoutInheritsAgentTimeout(t *testing.T) {
	o, err := parseAgentOverrides("execution: {bash: {timeout: 0s}}")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := code.ResolveAgentConfig(code.DefaultAgentConfig(), o)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Execution["bash"].Timeout != 0 {
		t.Fatal("explicit zero lost")
	}
}
