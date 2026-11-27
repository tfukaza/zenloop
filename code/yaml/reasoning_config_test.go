package yaml_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/code"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestNativeModelFieldsLoadAndBind(t *testing.T) {
	for _, tc := range []struct{ provider, field string }{{"openai", "reasoning_effort"}, {"anthropic", "effort"}, {"google", "thinking_level"}, {"inception", "reasoning_effort"}, {"openrouter", "reasoning_effort"}} {
		t.Run(tc.provider, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", fmt.Sprintf("model: {client: %s, id: test, %s: high}\ncompaction: {enabled: false}\n", tc.provider, tc.field))
			calls := 0
			setup, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: func(_ context.Context, d code.ModelDefinition) (model.Model, error) {
				calls++
				got := d.ReasoningEffort
				if tc.field == "effort" {
					got = d.Effort
				}
				if tc.field == "thinking_level" {
					got = d.ThinkingLevel
				}
				if got != "high" || d.Client != tc.provider {
					t.Fatalf("selection lost: %+v", d)
				}
				return &apiModelForReasoning{}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			if calls != 1 || setup.Root == nil || setup.Config.WorkingDir != dir {
				t.Fatalf("setup=%+v calls=%d", setup, calls)
			}
		})
	}
}

type apiModelForReasoning struct{}

func (*apiModelForReasoning) ModelID() string { return "test" }
func (*apiModelForReasoning) Generate(context.Context, model.Request) (model.Response, error) {
	panic("construction must not infer")
}

func TestRetiredNestedEffortYAMLRejected(t *testing.T) {
	for _, tc := range []struct{ provider, options string }{{"openai", "{reasoning: {effort: high}}"}, {"anthropic", "{output_config: {effort: high}}"}, {"google", "{thinking_level: high}"}, {"inception", "{reasoning_effort: high}"}} {
		t.Run(tc.provider, func(t *testing.T) {
			compiled := false
			for _, name := range code.Providers() {
				if name == tc.provider {
					compiled = true
				}
			}
			if !compiled {
				t.Skip("provider not compiled")
			}
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", fmt.Sprintf("model: {client: %s, id: test, options: %s}\n", tc.provider, tc.options))
			_, err := codeyaml.Load(t.Context(), dir)
			if err == nil || !strings.Contains(err.Error(), "field") {
				t.Fatalf("retired field accepted: %v", err)
			}
		})
	}
}

func TestSeparateCompactionModelPreservesNativeFields(t *testing.T) {
	for _, tc := range []struct{ provider, field string }{{"openai", "reasoning_effort"}, {"anthropic", "effort"}, {"google", "thinking_level"}, {"inception", "reasoning_effort"}, {"openrouter", "reasoning_effort"}} {
		t.Run(tc.provider, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", fmt.Sprintf("model: {client: %s, id: active}\ncompaction:\n  enabled: true\n  input_window_tokens: 10000\n  summary_input_window_tokens: 10000\n  model: {client: %s, id: summary, %s: high}\n", tc.provider, tc.provider, tc.field))
			calls := map[string]int{}
			_, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: func(_ context.Context, d code.ModelDefinition) (model.Model, error) {
				calls[d.ID]++
				value := d.ReasoningEffort
				if tc.field == "effort" {
					value = d.Effort
				}
				if tc.field == "thinking_level" {
					value = d.ThinkingLevel
				}
				if d.ID == "summary" && value != "high" {
					t.Fatalf("summary setting lost: %+v", d)
				}
				if d.ID == "active" && value != "" {
					t.Fatalf("summary setting leaked to active model: %+v", d)
				}
				return harnessModel(func(context.Context, model.Request) (model.Response, error) {
					t.Error("construction invoked inference")
					return model.Response{}, nil
				}), nil
			}})
			if err != nil || calls["active"] != 1 || calls["summary"] != 1 {
				t.Fatalf("calls=%v err=%v", calls, err)
			}
		})
	}
}
