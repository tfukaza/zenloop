package yaml_test

import (
	"context"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"strings"
	"testing"

	codeyaml "github.com/tfukaza/zenloop/code/yaml"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

type windowModel struct {
	summaryInput               int64
	window                     int64
	count                      int64
	primaryCalls, summaryCalls int
}

func (m *windowModel) ModelID() string           { return "custom-window-model" }
func (m *windowModel) InputContextWindow() int64 { return m.window }
func (m *windowModel) CountInputTokens(_ context.Context, r model.Request) (model.TokenCount, error) {
	if strings.Contains(r.SystemPrompt(), "structured conversation checkpoint") {
		tokens := int64(8500)
		if m.summaryInput > 0 {
			tokens = m.summaryInput
		}
		return model.TokenCount{Known: true, Tokens: tokens}, nil
	}
	if strings.HasPrefix(r.Messages().At(0).Text(), "[Conversation checkpoint]") {
		return model.TokenCount{Known: true, Tokens: 4000}, nil
	}
	return model.TokenCount{Known: true, Tokens: m.count}, nil
}
func (m *windowModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	text := "done"
	if strings.Contains(r.SystemPrompt(), "structured conversation checkpoint") {
		m.summaryCalls++
		text = "checkpoint"
	} else {
		m.primaryCalls++
	}
	return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: text})}, nil
}

func TestCoderCompactionDefaultsToEightyPercent(t *testing.T) {
	for _, tc := range []struct {
		name          string
		window, count int64
		section       string
		wantSummary   int
	}{
		{"at threshold", 10000, 8000, "", 0},
		{"above threshold", 10000, 8001, "", 1},
		{"different model window", 20000, 8500, "", 0},
		{"explicit threshold", 10000, 8500, "compaction: {input_window_tokens: 9000}\n", 0},
		{"disabled", 10000, 9000, "compaction: {enabled: false}\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", "tools: []\n"+tc.section)
			m := &windowModel{window: tc.window, count: tc.count}
			s, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: m})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			err = s.Start(strings.Repeat("input", 6200))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			if m.summaryCalls != tc.wantSummary || m.primaryCalls != 1 {
				t.Fatalf("summary=%d primary=%d", m.summaryCalls, m.primaryCalls)
			}
		})
	}
}

type unknownWindowModel struct{ windowModel }

func (*unknownWindowModel) InputContextWindow() int64 { return 0 }
func TestUnknownModelWindowRequiresOverride(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		wantError    bool
	}{
		{"missing", "", true},
		{"model override", "model: {input_context_window_tokens: 10000}\n", false},
		{"threshold override", "compaction: {input_window_tokens: 10000}\n", false},
		{"disabled", "compaction: {enabled: false}\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", "tools: []\n"+tc.config)
			m := &unknownWindowModel{windowModel: windowModel{count: 8500}}
			s, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: m})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			err = s.Start(strings.Repeat("input", 6000))
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Wait(t.Context())
			if (err != nil) != tc.wantError {
				t.Fatalf("unexpected error: %v", err)
			}
			wantSummaries := 0
			if tc.name == "model override" {
				wantSummaries = 1
			}
			if m.summaryCalls != wantSummaries {
				t.Fatalf("override summary calls=%d want %d", m.summaryCalls, wantSummaries)
			}
			if tc.wantError && (!strings.Contains(err.Error(), "input_context_window_tokens") || m.primaryCalls != 0) {
				t.Fatalf("missing actionable metadata error: %v", err)
			}
		})
	}
}

func TestCoderWindowTracksEffectiveModel(t *testing.T) {
	dir := t.TempDir()
	first := &windowModel{window: 10000, count: 8500}
	second := &windowModel{window: 20000, count: 8500}
	loaded, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: first})
	if err != nil {
		t.Fatal(err)
	}
	loaded.Root.Callbacks.Configure = func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
		var m model.Model = second
		return sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &m}}, nil
	}
	s, err := sdk.NewSession(t.Context(), loaded.Root, loaded.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	err = s.Start(strings.Repeat("x", 30000))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if first.primaryCalls != 0 || first.summaryCalls != 0 || second.primaryCalls != 1 || second.summaryCalls != 0 {
		t.Fatal("automatic budget captured baseline model")
	}
}

func TestSDKStillDoesNotInstallCompaction(t *testing.T) {
	m := &windowModel{window: 10000, count: 9000}
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	if s.Definition().Callbacks.ManageContext != nil {
		t.Fatal("SDK enabled compaction")
	}
	err = s.Start(strings.Repeat("x", 40000))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Wait(t.Context())
	if err != nil || m.summaryCalls != 0 || m.primaryCalls != 1 {
		t.Fatalf("SDK default: %v", err)
	}
}

func TestQueuedModelUpdateChangesDefaultSummaryCeiling(t *testing.T) {
	first := &windowModel{window: 10000, count: 8500}
	second := &windowModel{window: 20000, count: 17000, summaryInput: 18500}
	noTools := []string{}
	s, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: t.TempDir(), Model: first, RootOverrides: agentrecipe.AgentConfigUpdate{Tools: &noTools}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	err = s.Start(strings.Repeat("x", 30000))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.EditContext(t.Context(), func(c sdk.ContextEditContext) error {
		// Remove the earlier checkpoint so this fixture's native counter can
		// distinguish an incoming request from a newly verified replacement.
		window, err := c.Editor.Window()
		if err != nil {
			return err
		}
		if err := c.Editor.Remove(window.At(0).ID); err != nil {
			return err
		}
		_, err = c.Editor.AppendUser(strings.Repeat("y", 30000))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var selected model.Model = second
	op, err := s.Update(t.Context(), sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &selected}})
	if err != nil {
		t.Fatal(err)
	}
	task, err := op.Wait(t.Context())
	if err == nil && task == nil {
		err = s.Start("Continue with the updated configuration.")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if first.summaryCalls != 1 || second.summaryCalls != 1 || second.primaryCalls != 1 {
		t.Fatalf("budget did not follow effective model: first=%+v second=%+v", first, second)
	}
}

func TestExplicitThresholdRemainsFixedAfterModelChange(t *testing.T) {
	first := &windowModel{window: 10000, count: 8500}
	second := &windowModel{window: 20000, count: 17000}
	loaded, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: t.TempDir(), Model: first, RootOverrides: agentrecipe.AgentConfigUpdate{Compaction: agentrecipe.CompactionOverrides{InputWindowTokens: new(int64(18000))}}})
	if err != nil {
		t.Fatal(err)
	}
	loaded.Root.Callbacks.Configure = func(sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
		var selected model.Model = second
		return sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &selected}}, nil
	}
	s, err := sdk.NewSession(t.Context(), loaded.Root, loaded.Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	err = s.Start(strings.Repeat("x", 80000))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if second.summaryCalls != 0 || second.primaryCalls != 1 {
		t.Fatal("explicit threshold replaced by automatic threshold")
	}
}

func TestSeparateSummaryModelUsesItsOwnMetadata(t *testing.T) {
	for _, tc := range []struct {
		name               string
		reported, override int64
		wantError          bool
	}{
		{"known", 12000, 0, false},
		{"unknown", 0, 0, true},
		{"explicit", 0, 12000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			main := &windowModel{window: 10000, count: 8500}
			summary := &windowModel{window: tc.reported, summaryInput: 11000}
			cfg := codeyaml.SessionConfig{WorkingDir: t.TempDir(), Model: main, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return summary, nil }, RootOverrides: agentrecipe.AgentConfigUpdate{Compaction: agentrecipe.CompactionOverrides{Model: agentrecipe.ModelOverrides{ID: new("summary")}}}}
			if tc.override > 0 {
				cfg.RootOverrides.Compaction.Model.InputContextWindowTokens = &tc.override
			}
			s, err := codeyaml.NewSession(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			err = s.Start(strings.Repeat("x", 30000))
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Wait(t.Context())
			if (err != nil) != tc.wantError {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantError {
				if main.primaryCalls != 0 || summary.summaryCalls != 0 {
					t.Fatal("inference before rejecting unknown summary window")
				}
			} else if summary.summaryCalls != 1 || main.primaryCalls != 1 {
				t.Fatal("separate summary did not use own input ceiling")
			}
		})
	}
}

func TestTinyAutomaticModelWindowFailsBeforeInference(t *testing.T) {
	for _, window := range []int64{1, 2, 3} {
		m := &windowModel{window: window}
		s, err := codeyaml.NewSession(t.Context(), codeyaml.SessionConfig{WorkingDir: t.TempDir(), Model: m})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close(context.Background()) })
		err = s.Start("hello")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Wait(t.Context()); err == nil || m.primaryCalls != 0 {
			t.Fatalf("unusable window=%d: %v", window, err)
		}
	}
}
