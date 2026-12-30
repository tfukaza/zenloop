package compaction_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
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
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/work"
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

func TestImageCompactionInspectsOnlyOlderImagesOnce(t *testing.T) {
	var raw bytes.Buffer
	png.Encode(&raw, image.NewRGBA(image.Rect(0, 0, 2, 3)))
	im, err := model.NewImage("image/png", raw.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			images := 0
			calls := 0
			summary := generator(func(_ context.Context, r model.Request) (model.Response, error) {
				calls++
				msg := r.Messages().At(0)
				if strings.Contains(msg.Text(), base64.StdEncoding.EncodeToString(raw.Bytes())) {
					t.Fatal("base64 entered transcript")
				}
				for _, p := range msg.Content() {
					if !p.Image.Empty() {
						images++
						if images > 2 {
							t.Fatal("repeated image")
						}
						if !strings.Contains(msg.Text(), "historical message") || (!strings.Contains(msg.Text(), "text checkpoint") && !strings.Contains(msg.Text(), "visual fact checkpoint")) {
							t.Fatal("missing image provenance/checkpoint")
						}
						return answer("visual fact checkpoint"), nil
					}
				}
				return answer("text checkpoint"), nil
			})
			cfg := config(summary)
			cfg.Images = enabled
			cfg.SummaryInputWindowTokens = 20000
			c, err := compaction.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			s := session(t, &primary{count: counter}, c, nil)
			err = s.EditContext(t.Context(), func(ctx sdk.ContextEditContext) error {
				return ctx.Editor.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{{Message: model.NewMessage(model.MessageInput{Role: model.User, Content: []model.ContentPart{{Text: strings.Repeat("old data ", 700)}, {Image: im}, {Image: im}}})}, {Message: model.NewMessage(model.MessageInput{Role: model.User, Content: []model.ContentPart{{Text: "recent"}, {Image: im}}})}}}))
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = run(t, s); err != nil {
				t.Fatal(err)
			}
			want := 0
			if enabled {
				want = 2
			}
			if images != want || calls != want+1 {
				t.Fatalf("images=%d calls=%d", images, calls)
			}
			checkpoint := s.ContextWindow().At(0).Message.Text()
			if enabled && !strings.Contains(checkpoint, "visual fact") {
				t.Fatalf("visual fact omitted: %s", checkpoint)
			}
		})
	}
}

type runtimeProjectionModel struct {
	*primary
	promote bool
}

func (m *runtimeProjectionModel) PromotesRuntimeContext() bool { return m.promote }

func TestCompactionFoldsRuntimeCatalogAndUsesExactCandidateProjection(t *testing.T) {
	for _, promote := range []bool{false, true} {
		t.Run(fmt.Sprint(promote), func(t *testing.T) {
			var summaryCalls, primaryCalls int
			var candidate model.Request
			p := &runtimeProjectionModel{promote: promote, primary: &primary{
				count: func(r model.Request) (model.TokenCount, error) {
					count, err := counter(r)
					if count.Tokens == 500 && hasCheckpoint(r) {
						candidate = r
					}
					return count, err
				},
				generate: func(r model.Request) (model.Response, error) {
					primaryCalls++
					if primaryCalls == 1 {
						return answer("done"), nil
					}
					if !candidate.Equal(r) {
						return model.Response{}, errors.New("candidate count and dispatch diverged")
					}
					if r.RequestOnlyMessages().Len() != 1 || !strings.Contains(r.RequestOnlyMessages().At(0).Text(), "live timer") {
						return model.Response{}, errors.New("candidate changed the live suffix")
					}
					text := r.SystemPrompt()
					if !promote {
						var retained strings.Builder
						for _, m := range r.Input().Messages {
							retained.WriteString(m.Text())
						}
						if strings.Contains(text, "skills/keep-me") {
							return model.Response{}, errors.New("unqualified primary promoted a record")
						}
						text = retained.String()
					}
					if strings.Count(text, "skills/keep-me") != 1 || strings.Contains(text, "skills/discard-me") ||
						strings.Contains(text, "skills/remove-me") != (primaryCalls == 2) ||
						strings.Contains(text, "skills/late") != (primaryCalls == 3) {
						return model.Response{}, fmt.Errorf("unexpected catalog projection: %s", text)
					}
					return answer("done"), nil
				},
			}}
			summary := generator(func(_ context.Context, r model.Request) (model.Response, error) {
				summaryCalls++
				before, manifest, found := strings.Cut(r.Messages().At(0).Text(), "\nRuntime context eligible for discard (data):\n")
				if !found || strings.Contains(before, "skills/keep-me") || strings.Contains(before, "live timer") {
					return model.Response{}, errors.New("summary prompt mixed catalog or notice with conversation")
				}
				var entries []struct{ ID, Context string }
				if err := json.Unmarshal([]byte(manifest), &entries); err != nil {
					return model.Response{}, err
				}
				if summaryCalls == 1 {
					for _, entry := range entries {
						if strings.Contains(entry.Context, "skills/discard-me") {
							return answer(fmt.Sprintf(`{"checkpoint":"summarized first task","discard_runtime_context_ids":[%q]}`, entry.ID)), nil
						}
					}
					return model.Response{}, errors.New("discardable skill was not offered")
				}
				if strings.Contains(manifest, "skills/remove-me") || strings.Contains(manifest, "skills/discard-me") || !strings.Contains(manifest, "skills/late") {
					return model.Response{}, errors.New("discarded or removed skill resurfaced")
				}
				return answer(`{"checkpoint":"summarized second task","discard_runtime_context_ids":["unknown-record"]}`), nil
			})
			policy, err := compaction.New(config(summary))
			if err != nil {
				t.Fatal(err)
			}
			s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: p}, Callbacks: sdk.AgentCallbacks{
				PrepareContext: func(sdk.ModelCallContext) (sdk.ContextPreparation, error) {
					return sdk.ContextPreparation{SystemNotices: []string{"live timer"}}, nil
				},
				ManageContext: policy.Compact,
			}}, sdk.SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			if _, err := run(t, s); err != nil {
				t.Fatal(err)
			}
			install := func(skills []skill.Definition) {
				t.Helper()
				if err := s.WaitIdle(t.Context()); err != nil {
					t.Fatal(err)
				}
				op, err := s.Update(t.Context(), sdk.AgentUpdate{Skills: &skills})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := op.Wait(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := s.WaitIdle(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			keep := skill.Definition{Name: "keep-me", Description: "A skill to preserve", Instructions: "Instructions"}
			discard := skill.Definition{Name: "discard-me", Description: "A skill to forget", Instructions: "Instructions"}
			remove := skill.Definition{Name: "remove-me", Description: "A skill to uninstall", Instructions: "Instructions"}
			install([]skill.Definition{keep, discard, remove})
			seed(t, s, strings.Repeat("ordinary evidence ", 1000), "recent details")
			if _, err := run(t, s); err != nil {
				t.Fatal(err)
			}
			first := catalogRevision(t, s, "skills/keep-me")
			keep.Instructions = "Revision two"
			late := skill.Definition{Name: "late", Description: "A new skill", Instructions: "Instructions"}
			install([]skill.Definition{keep, discard, late})
			seed(t, s, strings.Repeat("more evidence ", 1000), "new details")
			if _, err := run(t, s); err != nil {
				t.Fatal(err)
			}
			if next := catalogRevision(t, s, "skills/keep-me"); next <= first || summaryCalls != 2 || primaryCalls != 3 {
				t.Fatalf("missed compaction refresh: revision %d -> %d, calls %d/%d", first, next, summaryCalls, primaryCalls)
			}
		})
	}
}

func hasCheckpoint(r model.Request) bool {
	for _, m := range r.Messages().All() {
		if strings.HasPrefix(m.Text(), "[Conversation checkpoint]\n") {
			return true
		}
	}
	return false
}

func catalogRevision(t *testing.T, s *sdk.Session, key string) uint64 {
	t.Helper()
	var revision uint64
	for _, entry := range s.ContextWindow().All() {
		if entry.Runtime.Key == key {
			if revision != 0 || entry.Kind != sdk.RuntimeBaselineKind {
				t.Fatalf("unexpected record for %q: %+v", key, entry)
			}
			revision = entry.Runtime.Revision
		}
	}
	if revision == 0 {
		t.Fatalf("missing catalog record for %q", key)
	}
	return revision
}

func TestSummaryToolPayloadAppearsOnceWithMetadata(t *testing.T) {
	for i, raw := range []string{`{"value":"unique-payload-中文","padding":"` + strings.Repeat("x", 8000) + `"}`, `malformed-unique-payload-中文` + strings.Repeat("x", 8000)} {
		t.Run([]string{"valid", "malformed"}[i], func(t *testing.T) {
			var fragments strings.Builder
			var retained []model.Request
			var original []string
			summary := generator(func(_ context.Context, req model.Request) (model.Response, error) {
				text := req.Messages().At(0).Text()
				retained = append(retained, req)
				original = append(original, text)
				_, fragment, ok := strings.Cut(text, "(consecutive data; fragments may continue an exchange):\n")
				if !ok || !utf8.ValidString(fragment) {
					return model.Response{}, errors.New("invalid fragment")
				}
				fragments.WriteString(fragment)
				return answer("checkpoint"), nil
			})
			cfg := config(summary)
			cfg.SummaryInputWindowTokens = 500
			cfg.MaxSummaryCalls = 32
			c, err := compaction.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			s := session(t, &primary{count: func(req model.Request) (model.TokenCount, error) {
				for _, m := range req.Messages().All() {
					if m.ToolResults().Len() > 0 {
						return model.TokenCount{Known: true, Tokens: 2000}, nil
					}
				}
				return model.TokenCount{Known: true, Tokens: 500}, nil
			}}, c, nil)
			failure := &model.ToolError{Message: "tool failed"}
			info := &work.Info{ID: "work-one", Kind: "tool", Name: "echo", Status: "complete"}
			err = s.EditContext(t.Context(), func(ctx sdk.ContextEditContext) error {
				return ctx.Editor.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{
					{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "call-one", Name: "echo", Arguments: []byte(`not-json`)})}})},
					{Message: model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call-one", Name: "echo", Data: []byte(raw), Error: failure, Work: info})}})},
					{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "recent-one"})},
					{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "recent-two"})},
				}}))
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = run(t, s); err != nil {
				t.Fatal(err)
			}
			for i, req := range retained {
				if req.Messages().At(0).Text() != original[i] {
					t.Fatal("retained request changed after buffer reuse")
				}
			}
			text := fragments.String()
			if strings.Count(text, "unique-payload-") != 1 {
				t.Fatalf("payload occurrences: %d", strings.Count(text, "unique-payload-"))
			}
			dec := json.NewDecoder(strings.NewReader(text))
			var batch []struct {
				ToolCalls []struct {
					Arguments string `json:"arguments"`
				} `json:"tool_calls"`
				ToolResults []struct {
					CallID        string           `json:"call_id"`
					Name          string           `json:"name"`
					Data          string           `json:"data"`
					Error         *model.ToolError `json:"error"`
					Work          *work.Info       `json:"work"`
					ProviderError *model.ToolError `json:"provider_error"`
				} `json:"tool_results"`
			}
			if err := dec.Decode(&batch); err != nil {
				t.Fatal(err)
			}
			if len(batch) != 2 || batch[0].ToolCalls[0].Arguments != "not-json" {
				t.Fatal("tool batch or malformed arguments changed")
			}
			result := batch[1].ToolResults[0]
			if result.Data != raw || result.CallID != "call-one" || result.Name != "echo" || result.Error == nil || *result.Error != *failure || result.Work == nil || *result.Work != *info {
				t.Fatal("tool metadata changed")
			}
			if json.Valid([]byte(raw)) {
				if result.ProviderError != nil {
					t.Fatal("unexpected provider error")
				}
			} else if result.ProviderError == nil || result.ProviderError.Message != "invalid tool result" {
				t.Fatal("invalid-result provider failure lost")
			}
		})
	}
}

func TestFinalSummaryAtCallLimitReusesCountedRequest(t *testing.T) {
	var counted model.Message
	calls := 0
	summary := countedGenerator{count: func(req model.Request) int64 { counted = req.Messages().At(0); return 100 }, generator: func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if counted != req.Messages().At(0) {
			return model.Response{}, errors.New("accepted request was reconstructed")
		}
		return answer("checkpoint"), nil
	}}
	cfg := config(summary)
	cfg.MaxSummaryCalls = 1
	c, err := compaction.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := session(t, &primary{count: counter}, c, nil)
	seed(t, s, strings.Repeat("x", 8000), "recent")
	if _, err = run(t, s); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("summary calls=%d", calls)
	}
}

type spanRecorder struct {
	tracing.ProcessorBase
	mu    sync.Mutex
	spans []tracing.SpanSnapshot
}

func (r *spanRecorder) OnSpanEnd(_ context.Context, s tracing.SpanSnapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spans = append(r.spans, s)
}

func (r *spanRecorder) only(t *testing.T, match func(tracing.SpanSnapshot) bool) tracing.SpanSnapshot {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []tracing.SpanSnapshot
	for _, s := range r.spans {
		if match(s) {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("matching spans=%d want 1: %+v", len(found), r.spans)
	}
	return found[0]
}

func TestCompactionTracesSummaryCallAndOutcome(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
		outcome string
	}{
		{"success", nil, "success"},
		{"failure", errors.New("summary unavailable"), "error"},
		{"timeout", fmt.Errorf("provider: %w", context.DeadlineExceeded), "timeout"},
		{"canceled", fmt.Errorf("provider: %w", context.Canceled), "canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := new(spanRecorder)
			provider, err := tracing.NewProvider(tracing.Config{
				Content:    tracing.ContentConfig{ModelInput: true, ModelOutput: true, Errors: true},
				Processors: []tracing.Processor{recorder},
			})
			if err != nil {
				t.Fatal(err)
			}
			c, err := compaction.New(config(generator(func(context.Context, model.Request) (model.Response, error) {
				if tc.failure != nil {
					return model.Response{}, tc.failure
				}
				return answer("checkpoint"), nil
			})))
			if err != nil {
				t.Fatal(err)
			}
			s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: &primary{count: counter}}, Callbacks: sdk.AgentCallbacks{ManageContext: c.Compact}}, sdk.SessionConfig{Tracing: provider})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			seed(t, s, strings.Repeat("history-", 800), "recent")
			if _, err := run(t, s); (err != nil) != (tc.failure != nil) {
				t.Fatalf("run error=%v", err)
			}

			compact := recorder.only(t, func(s tracing.SpanSnapshot) bool { return s.Kind == "compaction" })
			after := 2000.0
			if tc.failure == nil {
				after = 500
			}
			if compact.Outcome != tc.outcome || compact.Measurements["compaction.before_tokens"] != 2000 || compact.Measurements["compaction.after_tokens"] != after || compact.Measurements["compaction.token_reduction"] != 2000-after {
				t.Errorf("compaction span: %+v", compact)
			}
			summary := recorder.only(t, func(s tracing.SpanSnapshot) bool {
				return s.Kind == "model" && s.Operation.Attributes["purpose"] == "compaction"
			})
			if summary.Name != "summary" || summary.Operation.Attributes["model"] != "summary" || summary.Outcome != tc.outcome || summary.Parent.SpanID != compact.Context.SpanID {
				t.Errorf("summary span: %+v", summary)
			}
			if summary.Operation.Attributes["content.model_input"] == "" {
				t.Error("summary span omitted enabled input content")
			}
			failure, failed := summary.Result.Attributes["content.error"]
			if tc.failure == nil {
				if failed || summary.Result.Attributes["content.model_output"] != "checkpoint" || summary.Measurements["model.input_tokens"] != 3 || summary.Measurements["model.output_tokens"] != 2 || summary.Measurements["model.total_tokens"] != 5 {
					t.Errorf("successful summary result: %+v", summary.Result)
				}
			} else if !strings.Contains(failure, tc.failure.Error()) {
				t.Errorf("summary error content=%q want %q", failure, tc.failure)
			}
		})
	}
}
