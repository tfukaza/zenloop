package compaction_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/compaction"
	"github.com/tfukaza/zenloop/sdk/model"
)

type primary struct {
	count    func(model.Request) (model.TokenCount, error)
	generate func(model.Request) (model.Response, error)
}

func (*primary) ModelID() string { return "primary" }

func (m *primary) Generate(_ context.Context, r model.Request) (model.Response, error) {
	if m.generate != nil {
		return m.generate(r)
	}
	return answer("done"), nil
}
func (m *primary) CountInputTokens(_ context.Context, r model.Request) (model.TokenCount, error) {
	return m.count(r)
}

type generator func(context.Context, model.Request) (model.Response, error)

func (generator) ModelID() string { return "summary" }

func (f generator) Generate(c context.Context, r model.Request) (model.Response, error) {
	return f(c, r)
}
func answer(s string) model.Response {
	return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: s}), Usage: model.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5}}
}
func config(summary model.Model) compaction.Config {
	return compaction.Config{InputWindowTokens: 1000, TargetTokens: 700, SummaryTokens: 100, KeepRecentMessages: 2, Model: summary, SummaryInputWindowTokens: 10000, Logger: slog.New(slog.DiscardHandler)}
}
func counter(r model.Request) (model.TokenCount, error) {
	tokens := int64(500)
	for _, m := range r.Messages().All() {
		if len(m.Text()) > 4000 {
			tokens = 2000
		}
	}
	return model.TokenCount{Known: true, Tokens: tokens, Source: "native", Accuracy: "exact"}, nil
}
func session(t *testing.T, p model.Model, c *compaction.Compactor, extra sdk.ManageContextCallback) *sdk.Session {
	t.Helper()
	callback := c.Compact
	if extra != nil {
		callback = extra
	}
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: p}, Callbacks: sdk.AgentCallbacks{ManageContext: callback}}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s
}
func seed(t *testing.T, s *sdk.Session, texts ...string) {
	t.Helper()
	if err := s.EditContext(t.Context(), func(c sdk.ContextEditContext) error {
		for _, text := range texts {
			if _, err := c.Editor.AppendUser(text); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
func run(t *testing.T, s *sdk.Session) (sdk.TaskResult, error) {
	t.Helper()
	err := s.Start("latest request")
	if err != nil {
		return sdk.TaskResult{}, err
	}
	return s.Wait(t.Context())
}

func TestCompactSummaryCommitAndLogging(t *testing.T) {
	var logs bytes.Buffer
	calls := 0
	secret := strings.Repeat("private-history-", 800)
	summary := generator(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		if r.Tools().Len() != 0 || !strings.Contains(r.Messages().At(0).Text(), secret) || !strings.Contains(r.SystemPrompt(), "custom requirements") {
			return model.Response{}, errors.New("wrong summary request")
		}
		return answer("checkpoint secret"), nil
	})
	cfg := config(summary)
	cfg.Prompt = "custom requirements"
	cfg.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, err := compaction.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := &primary{count: counter, generate: func(r model.Request) (model.Response, error) {
		if r.Messages().Len() != 3 || !strings.Contains(r.Messages().At(0).Text(), "checkpoint secret") || r.Messages().At(1).Text() != "recent" || r.Messages().At(2).Text() != "latest request" {
			return model.Response{}, fmt.Errorf("wrong replacement: %+v", r.Messages())
		}
		return answer("done"), nil
	}}
	s := session(t, p, c, nil)
	seed(t, s, secret, "recent")
	before := s.ContextWindow()
	result, err := run(t, s)
	if err != nil {
		t.Fatal(err)
	}
	after := s.ContextWindow()
	if calls != 1 || result.ModelCalls != 1 || result.Usage.TotalTokens != 10 || after.At(1).ID != before.At(1).ID {
		t.Fatalf("calls=%d result=%+v history=%+v", calls, result, after)
	}
	text := logs.String()
	if !strings.Contains(text, "compaction completed") || !strings.Contains(text, "task_id=") || strings.Contains(text, secret) || strings.Contains(text, "checkpoint secret") {
		t.Fatalf("unsafe logs: %s", text)
	}
}

func TestCompactionPreservesRequestOnlySuffix(t *testing.T) {
	for _, editFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("edit_first=%t", editFirst), func(t *testing.T) {
			counts := 0
			checkNotice := func(r model.Request) error {
				if r.RequestOnlyMessages().Len() != 1 || r.RequestOnlyMessages().At(0).Text() != "[System notice]\ntemporary" || r.Messages().Len() != len(r.Input().Messages)+1 {
					return errors.New("request-only suffix was lost or duplicated")
				}
				for _, message := range r.Input().Messages {
					if strings.Contains(message.Text(), "temporary") {
						return errors.New("notice became retained context")
					}
				}
				return nil
			}
			p := &primary{
				count: func(r model.Request) (model.TokenCount, error) {
					counts++
					if err := checkNotice(r); err != nil {
						return model.TokenCount{}, err
					}
					return counter(r)
				},
				generate: func(r model.Request) (model.Response, error) {
					if err := checkNotice(r); err != nil {
						return model.Response{}, err
					}
					if len(r.Input().Messages) != 3 || !strings.Contains(r.Messages().At(0).Text(), "checkpoint") {
						return model.Response{}, errors.New("wrong compacted history")
					}
					return answer("done"), nil
				},
			}
			c, err := compaction.New(config(generator(func(_ context.Context, r model.Request) (model.Response, error) {
				if r.RequestOnlyMessages().Len() != 0 || strings.Contains(r.Messages().At(0).Text(), "temporary") {
					return model.Response{}, errors.New("notice leaked into summary input")
				}
				return answer("checkpoint"), nil
			})))
			if err != nil {
				t.Fatal(err)
			}
			s, err := sdk.NewSession(t.Context(), &sdk.Agent{
				Parameters: agentctx.AgentParameters{Model: p},
				Callbacks: sdk.AgentCallbacks{
					PrepareContext: func(sdk.ModelCallContext) (sdk.ContextPreparation, error) {
						return sdk.ContextPreparation{SystemNotices: []string{"temporary"}}, nil
					},
					ManageContext: func(ctx sdk.ContextManagementContext) error {
						if editFirst {
							messages := append([]sdk.ContextMessage{{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "preface"})}}, ctx.Window.Input().Messages...)
							if err := ctx.Editor.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{Messages: messages})); err != nil {
								return err
							}
						}
						return c.Compact(ctx)
					},
				},
			}, sdk.SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			seed(t, s, strings.Repeat("old history ", 1000), "recent")
			if _, err := run(t, s); err != nil {
				t.Fatal(err)
			}
			if counts != 2 {
				t.Fatalf("wanted pre/post compaction token counts, got %d", counts)
			}
			for _, message := range s.History().All() {
				if strings.Contains(message.Text(), "temporary") {
					t.Fatal("notice persisted in history")
				}
			}
		})
	}
}

func TestCompactionFailureLeavesOriginalWindow(t *testing.T) {
	failure := errors.New("upstream secret must not be logged")
	cases := []struct {
		name     string
		response model.Response
		err      error
	}{
		{"provider", answer(""), failure},
		{"empty", answer(""), nil},
		{"truncated", model.Response{StopReason: model.OutputLimit, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "partial"})}, nil},
		{"tool", model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "bad", ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "x", Name: "bad"})}})}, nil},
		{"role", model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "bad"})}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			cfg := config(generator(func(context.Context, model.Request) (model.Response, error) { return tc.response, tc.err }))
			cfg.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			c, err := compaction.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var original sdk.ContextWindow
			s := session(t, &primary{count: counter}, c, func(ctx sdk.ContextManagementContext) error { original = ctx.Window; return c.Compact(ctx) })
			seed(t, s, strings.Repeat("x", 10000))
			result, err := run(t, s)
			if err == nil || !reflect.DeepEqual(s.ContextWindow(), original) {
				t.Fatalf("failure mutated history: %v", err)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("lost error: %v", err)
			}
			if result.Usage.TotalTokens != tc.response.Usage.TotalTokens || strings.Contains(logs.String(), failure.Error()) {
				t.Fatalf("usage/logging: %+v %s", result, logs.String())
			}
		})
	}
}

type countedGenerator struct {
	generator
	count func(model.Request) int64
}

func (m countedGenerator) CountInputTokens(_ context.Context, r model.Request) (model.TokenCount, error) {
	return model.TokenCount{Known: true, Tokens: m.count(r), Accuracy: "exact", Source: "native"}, nil
}

func TestCompactionChunkingAndCallLimit(t *testing.T) {
	for _, limit := range []int{12, 1} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			calls := 0
			var fragments []string
			measure := func(r model.Request) int64 {
				size := len(r.SystemPrompt())
				for _, m := range r.Messages().All() {
					size += len(m.Text())
				}
				return int64(size)
			}
			summary := countedGenerator{count: measure, generator: generator(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				if measure(r) > 6000 {
					return model.Response{}, errors.New("native summary input ceiling exceeded")
				}
				text := r.Messages().At(0).Text()
				marker := "(consecutive data; fragments may continue an exchange):\n"
				pos := strings.Index(text, marker)
				if pos < 0 {
					return model.Response{}, errors.New("missing fragment label")
				}
				fragment := text[pos+len(marker):]
				if !utf8.ValidString(fragment) {
					return model.Response{}, errors.New("split UTF-8 rune")
				}
				if calls > 1 && !strings.Contains(text, "Previous checkpoint:\nrolling checkpoint\n") {
					return model.Response{}, errors.New("lost running checkpoint")
				}
				fragments = append(fragments, fragment)
				return answer("rolling checkpoint"), nil
			})}
			cfg := config(summary)
			cfg.SummaryInputWindowTokens = 6000
			cfg.MaxSummaryCalls = limit
			c, err := compaction.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var original sdk.ContextWindow
			s := session(t, &primary{count: counter}, c, func(ctx sdk.ContextManagementContext) error { original = ctx.Window; return c.Compact(ctx) })
			old := strings.Repeat("日本語", 900)
			seed(t, s, old, "recent")
			_, err = run(t, s)
			if limit == 1 {
				if err == nil || calls != 1 || !reflect.DeepEqual(s.ContextWindow(), original) {
					t.Fatalf("limit: calls=%d err=%v", calls, err)
				}
			} else {
				if err != nil || calls < 2 {
					t.Fatalf("chunking: calls=%d err=%v", calls, err)
				}
				var records []string
				for _, text := range []string{old, "recent", "latest request"} {
					data, _ := json.Marshal([]model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: text})})
					records = append(records, string(data))
				}
				if strings.Join(fragments, "") != strings.Join(records, "\n") {
					t.Fatal("transcript fragments lost or reordered data")
				}
			}
		})
	}
}

func TestNativeCountingAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		count       model.TokenCount
		err         error
		wantFailure bool
	}{
		{"zero", model.TokenCount{Known: true, Tokens: 0}, nil, false},
		{"below", model.TokenCount{Known: true, Tokens: 900}, nil, false},
		{"operational", model.TokenCount{}, errors.New("count offline"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c, err := compaction.New(config(generator(func(context.Context, model.Request) (model.Response, error) { calls++; return answer("summary"), nil })))
			if err != nil {
				t.Fatal(err)
			}
			s := session(t, &primary{count: func(model.Request) (model.TokenCount, error) { return tc.count, tc.err }}, c, nil)
			seed(t, s, strings.Repeat("x", 10000))
			_, err = run(t, s)
			if (err != nil) != tc.wantFailure || calls != 0 {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
	t.Run("cancel after generation", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		cfg := config(generator(func(ctx context.Context, _ model.Request) (model.Response, error) {
			close(started)
			select {
			case <-ctx.Done():
				return answer("summary"), nil
			case <-release:
				return answer("summary"), nil
			}
		}))
		c, err := compaction.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		var original sdk.ContextWindow
		s := session(t, &primary{count: counter}, c, func(ctx sdk.ContextManagementContext) error { original = ctx.Window; return c.Compact(ctx) })
		seed(t, s, strings.Repeat("x", 10000))
		err = s.Start("latest request")
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("summary not started")
		}
		tasks := s.Tasks()
		task := tasks[len(tasks)-1]
		task.Cancel()
		close(release)
		result, waitErr := task.Wait(t.Context())
		err = waitErr
		if result.Usage.TotalTokens != 5 {
			t.Fatalf("lost canceled summary usage: %+v", result)
		}
		if err == nil || !reflect.DeepEqual(s.ContextWindow(), original) {
			t.Fatalf("cancellation: %v", err)
		}
	})
}

func TestSharedCompactorConcurrentAgents(t *testing.T) {
	c, err := compaction.New(config(generator(func(_ context.Context, r model.Request) (model.Response, error) {
		text := r.Messages().At(0).Text()
		a, b := strings.Contains(text, "agent-A"), strings.Contains(text, "agent-B")
		if a == b {
			return model.Response{}, errors.New("cross-agent transcript leakage")
		}
		if a {
			return answer("checkpoint A"), nil
		}
		return answer("checkpoint B"), nil
	})))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, id := range []string{"A", "B"} {
		p := &primary{count: counter, generate: func(r model.Request) (model.Response, error) {
			if !strings.Contains(r.Messages().At(0).Text(), "checkpoint "+id) {
				return model.Response{}, errors.New("wrong agent checkpoint")
			}
			return answer("done " + id), nil
		}}
		s := session(t, p, c, nil)
		seed(t, s, strings.Repeat("agent-"+id, 2000), "recent")
		err := s.Start("latest request")
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			result, err := s.Wait(t.Context())
			if err != nil || result.Text != "done "+id || result.Usage.TotalTokens != 10 {
				t.Errorf("agent %s: %+v %v", id, result, err)
			}
		})
	}
	wg.Wait()
}

func TestConfigValidation(t *testing.T) {
	for _, cfg := range []compaction.Config{{}, {InputWindowTokens: -1}, {InputWindowTokens: 1000, TargetTokens: 1000}, {InputWindowTokens: 1000, KeepRecentMessages: -1}, {InputWindowTokens: 1000, Model: generator(nil)}, {InputWindowTokens: 1000, MaxSummaryCalls: -1}, {InputWindowTokens: 1000, SummaryTokens: 900}, {InputWindowTokens: 1000, Timeout: -1}} {
		if _, err := compaction.New(cfg); err == nil {
			t.Fatalf("accepted %+v", cfg)
		}
	}
}

func TestTighteningReducesOptionalRetentionAndBoundsCalls(t *testing.T) {
	for _, impossible := range []bool{false, true} {
		t.Run(fmt.Sprint(impossible), func(t *testing.T) {
			calls := 0
			cfg := config(generator(func(context.Context, model.Request) (model.Response, error) {
				calls++
				return answer(strings.Repeat("s", 128>>min(calls-1, 3))), nil
			}))
			cfg.KeepRecentMessages = 8
			c, err := compaction.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			p := &primary{count: func(r model.Request) (model.TokenCount, error) {
				tokens := int64(800)
				if r.Messages().Len() > 2 {
					tokens = 2000
				}
				if !impossible && r.Messages().Len() == 2 {
					tokens = 500
				}
				return model.TokenCount{Known: true, Tokens: tokens}, nil
			}}
			var original sdk.ContextWindow
			s := session(t, p, c, func(ctx sdk.ContextManagementContext) error { original = ctx.Window; return c.Compact(ctx) })
			seed(t, s, strings.Repeat("old", 4000), "optional1", "optional2")
			_, err = run(t, s)
			if calls != 4 {
				t.Fatalf("tightening bound: calls=%d err=%v", calls, err)
			}
			if impossible {
				if err == nil || !reflect.DeepEqual(s.ContextWindow(), original) {
					t.Fatalf("impossible target mutated window: %v", err)
				}
			} else if err != nil || s.History().Len() != 3 {
				t.Fatalf("retention not reduced: %v %+v", err, s.History())
			}
		})
	}
}

func TestHelperRefreshesEarlierEditorChanges(t *testing.T) {
	calls := 0
	cfg := config(generator(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		if strings.Contains(r.Messages().At(0).Text(), "removed sentinel") {
			return model.Response{}, errors.New("summarized stale history")
		}
		return answer("fresh checkpoint"), nil
	}))
	c, err := compaction.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := session(t, &primary{count: counter}, c, func(ctx sdk.ContextManagementContext) error {
		if err := ctx.Editor.Remove(ctx.Window.At(0).ID); err != nil {
			return err
		}
		return c.Compact(ctx)
	})
	seed(t, s, "removed sentinel", strings.Repeat("old", 4000), "recent")
	if _, err := run(t, s); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}
}

func TestOverweightRunningCheckpointIsRecompressed(t *testing.T) {
	calls := 0
	measure := func(r model.Request) int64 {
		size := len(r.SystemPrompt())
		for _, m := range r.Messages().All() {
			size += len(m.Text())
		}
		return int64(size)
	}
	summary := countedGenerator{count: measure, generator: generator(func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		if measure(r) > 6000 {
			return model.Response{}, errors.New("summary request exceeded native ceiling")
		}
		if calls == 1 {
			return answer(strings.Repeat("oversized-checkpoint", 350)), nil
		}
		return answer("compressed checkpoint"), nil
	})}
	cfg := config(summary)
	cfg.SummaryInputWindowTokens = 6000
	c, err := compaction.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := session(t, &primary{count: counter}, c, nil)
	seed(t, s, strings.Repeat("日本語", 1800), "recent")
	if _, err := run(t, s); err != nil {
		t.Fatal(err)
	}
	if calls < 4 {
		t.Fatalf("running checkpoint not recompressed: %d", calls)
	}
}

func TestDefaultSummaryModelWithUnavailableNativeCounts(t *testing.T) {
	for _, unsupported := range []bool{false, true} {
		t.Run(fmt.Sprint(unsupported), func(t *testing.T) {
			summaries, primaryCalls := 0, 0
			p := &primary{count: func(model.Request) (model.TokenCount, error) {
				if unsupported {
					return model.TokenCount{}, model.ErrTokenCountingUnsupported
				}
				return model.TokenCount{}, nil
			}, generate: func(r model.Request) (model.Response, error) {
				if strings.Contains(r.SystemPrompt(), "structured conversation checkpoint") {
					summaries++
					return answer("active model checkpoint"), nil
				}
				primaryCalls++
				if r.Messages().Len() != 3 || !strings.Contains(r.Messages().At(0).Text(), "active model checkpoint") {
					return model.Response{}, errors.New("default model did not compact")
				}
				return answer("done"), nil
			}}
			c, err := compaction.New(config(nil))
			if err != nil {
				t.Fatal(err)
			}
			s := session(t, p, c, nil)
			seed(t, s, strings.Repeat("old", 4000), "recent")
			result, err := run(t, s)
			if err != nil || summaries != 1 || primaryCalls != 1 || result.ModelCalls != 1 || result.Usage.TotalTokens != 10 {
				t.Fatalf("default model: summaries=%d primary=%d result=%+v err=%v", summaries, primaryCalls, result, err)
			}
		})
	}
}

func TestRepeatedCompactionFoldsOldCheckpointWithoutMatchingUserText(t *testing.T) {
	summaries, counts := 0, 0
	summary := generator(func(_ context.Context, r model.Request) (model.Response, error) {
		summaries++
		if summaries == 2 && !strings.Contains(r.Messages().At(0).Text(), "checkpoint version 1") {
			return model.Response{}, errors.New("previous checkpoint not folded into summary input")
		}
		return answer(fmt.Sprintf("checkpoint version %d", summaries)), nil
	})
	cfg := config(summary)
	cfg.KeepRecentMessages = 8
	c, err := compaction.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := &primary{count: func(model.Request) (model.TokenCount, error) {
		counts++
		if counts > 4 {
			return model.TokenCount{}, errors.New("unexpected counting call")
		}
		tokens := int64(2000)
		if counts%2 == 0 {
			tokens = 500
		}
		return model.TokenCount{Known: true, Tokens: tokens}, nil
	}, generate: func(model.Request) (model.Response, error) {
		out := answer("done")
		out.InputTokenCount = &model.TokenCount{Known: true, Tokens: 2000}
		return out, nil
	}}
	s := session(t, p, c, nil)
	const literal = "[Conversation checkpoint]\nuser supplied literal"
	seed(t, s, strings.Repeat("old", 4000), literal)
	if _, err := run(t, s); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, s); err != nil {
		t.Fatal(err)
	}
	checkpoints := 0
	literalRetained := false
	for _, entry := range s.ContextWindow().All() {
		if entry.Kind != "" {
			checkpoints++
			if !strings.Contains(entry.Message.Text(), "checkpoint version 2") {
				t.Fatal("old checkpoint retained verbatim")
			}
		}
		literalRetained = literalRetained || entry.Message.Text() == literal
	}
	if summaries != 2 || checkpoints != 1 || !literalRetained {
		t.Fatalf("summaries=%d checkpoints=%d user literal=%v", summaries, checkpoints, literalRetained)
	}
}
