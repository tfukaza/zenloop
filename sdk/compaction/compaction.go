// Package compaction supplies an optional context-management policy. The core SDK
// does not import it. Compact is suitable for AgentCallbacks.ManageContext.
package compaction

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

// Config selects budgets in input tokens, independently of a model's output cap.
// Zero optional budgets select defaults. A separate Model requires its own input
// ceiling. Model and Logger are shared; the remaining configuration is copied.
type Config struct {
	// Images enables native image input for the summarizer independently of the agent.
	Images                   bool
	InputWindowTokens        int64
	TargetTokens             int64
	KeepRecentMessages       int
	SummaryTokens            int64
	MaxSummaryCalls          int
	Model                    model.Model
	SummaryInputWindowTokens int64
	Prompt                   string
	Timeout                  time.Duration
	Logger                   *slog.Logger
}

// Compactor is an immutable policy safe to share across concurrent agents.
type Compactor struct{ config Config }

const checkpointKind = "zenloop.compaction.checkpoint"

// New validates configuration without inference or counting requests.
func New(cfg Config) (*Compactor, error) {
	if cfg.InputWindowTokens <= 0 || cfg.InputWindowTokens > math.MaxInt64/4 {
		return nil, errors.New("compaction: input window must be positive and bounded")
	}
	if cfg.TargetTokens == 0 {
		cfg.TargetTokens = cfg.InputWindowTokens/10*7 + cfg.InputWindowTokens%10*7/10
	}
	if cfg.KeepRecentMessages == 0 {
		cfg.KeepRecentMessages = 8
	}
	if cfg.SummaryTokens == 0 {
		cfg.SummaryTokens = min(2048, cfg.TargetTokens/4)
	}
	if cfg.MaxSummaryCalls == 0 {
		cfg.MaxSummaryCalls = 12
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 120 * time.Second
	}
	if cfg.Images && cfg.Model != nil {
		if support, ok := cfg.Model.(model.ImageInput); ok && len(support.ImageInputFormats()) == 0 {
			return nil, errors.New("compaction: summary model does not support images")
		}
	}
	if cfg.Model != nil && cfg.SummaryInputWindowTokens <= 0 {
		return nil, errors.New("compaction: separate model requires summary input window")
	}
	if cfg.SummaryInputWindowTokens == 0 {
		cfg.SummaryInputWindowTokens = cfg.InputWindowTokens
	}
	if cfg.TargetTokens <= 0 || cfg.TargetTokens >= cfg.InputWindowTokens || cfg.KeepRecentMessages < 1 || cfg.SummaryTokens < 1 || cfg.SummaryTokens > cfg.TargetTokens/4 || cfg.MaxSummaryCalls < 1 || cfg.Timeout < 0 || cfg.SummaryInputWindowTokens <= 0 || cfg.SummaryInputWindowTokens > math.MaxInt64/4 {
		return nil, errors.New("compaction: invalid target, retention, summary budget, call limit, or timeout")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Compactor{config: cfg}, nil
}

type attempt struct {
	compactor *Compactor
	callback  sdk.ContextManagementContext
	model     model.Model
	calls     int
	usage     model.Usage
	logger    *slog.Logger
	reference string
}

// Compact leaves history untouched unless a complete validated replacement fits
// the target budget. It owns logging and auxiliary usage accounting. Estimates
// cannot guarantee a provider will accept the resulting request.
func (c *Compactor) Compact(ctx sdk.ContextManagementContext) (err error) {
	if ctx.Context == nil || ctx.Agent == nil || ctx.Request == nil || ctx.Editor == nil {
		return errors.New("compaction: active context-management callback required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	window, err := ctx.Editor.Window()
	if err != nil {
		return err
	}
	if !window.Equal(ctx.Window) {
		ctx.Request, err = ctx.PrepareWindow(window)
		if err != nil {
			return err
		}
		ctx.Window = window
	}
	before, err := c.measure(ctx, ctx.Request, true)
	if err != nil {
		c.config.Logger.ErrorContext(ctx, "compaction measurement failed", "agent_id", ctx.Agent.ID, "task_id", ctx.TaskID)
		return fmt.Errorf("compaction: measure request: %w", err)
	}
	if before.Tokens <= c.config.InputWindowTokens {
		return nil
	}
	provider := tracing.FromContext(ctx)
	afterTokens := before.Tokens
	spanCtx, span := provider.StartSpan(ctx, tracing.Operation{Name: "compaction", Kind: tracing.KindCompaction})
	ctx.Context = spanCtx
	defer func() {
		span.End(tracing.Result{Outcome: tracing.Outcome(err), Measurements: map[string]float64{"compaction.before_tokens": float64(before.Tokens), "compaction.after_tokens": float64(afterTokens), "compaction.token_reduction": float64(max(0, before.Tokens-afterTokens))}})
	}()
	selected := c.config.Model
	if selected == nil {
		selected = ctx.Agent.Parameters.Model
	}
	if selected == nil {
		return errors.New("compaction: model required")
	}
	if c.config.Images {
		if supported, ok := selected.(model.ImageInput); ok && len(supported.ImageInputFormats()) == 0 {
			return errors.New("compaction: summary model does not support images")
		}
	}
	a := attempt{compactor: c, callback: ctx, model: selected, reference: ctx.BaseSystemPrompt(), logger: c.config.Logger.With("agent_id", ctx.Agent.ID, "session_id", ctx.Agent.Session.ID, "task_id", ctx.TaskID, "model_call", ctx.ModelCall, "summary_model", selected.ModelID())}
	started := time.Now()
	a.logger.InfoContext(ctx, "compaction started", "input_tokens", before.Tokens, "accuracy", before.Accuracy, "source", before.Source)
	defer func() {
		attrs := []any{"summary_calls", a.calls, "input_tokens", a.usage.InputTokens, "output_tokens", a.usage.OutputTokens, "total_tokens", a.usage.TotalTokens, "duration", time.Since(started)}
		if err != nil {
			a.logger.ErrorContext(ctx, "compaction failed", attrs...)
		}
	}()
	keep, protected, err := retention(ctx.Window, c.config.KeepRecentMessages, ctx.TaskID, ctx.ModelCall)
	if err != nil {
		return err
	}
	var exposures toolExposures
	caps := model.ToolLoadingCapabilitiesOf(ctx.Agent.Parameters.Model)
	if caps.ClientSearch || caps.RetainToolExposures {
		exposures, keep, err = foldToolExposures(ctx.Window, keep, protected, ctx.Agent.BackgroundWork, ctx.CurrentToolExposure)
		if err != nil {
			return err
		}
	} else {
		exposures.entries = ctx.Window.ToolExposures()
	}
	reset, err := a.reset(keep)
	if errors.Is(err, model.ErrToolExposureResetUnsafe) {
		// Summarize optional signed units as whole exchanges when they cannot be replayed.
		keep = slices.DeleteFunc(keep, func(entry sdk.ContextMessage) bool { return !protected[entry.ID] })
		reset, err = a.reset(keep)
	}
	if err != nil {
		if errors.Is(err, model.ErrToolExposureResetUnsafe) {
			a.logger.DebugContext(ctx, "compaction deferred", "reason", err)
			return nil
		}
		return err
	}
	source, err := transcript(ctx.Window)
	if err != nil {
		return err
	}
	baseline := runtimeBaseline(ctx.Window)
	start := runtimeCandidateStart(ctx.Window, len(baseline)+exposures.candidateCount())
	candidates := runtimeCandidates(baseline, start, ctx.TaskID, ctx.ProtectedRuntimeKeys(), exposures)
	decision, err := a.summarize(source, c.config.SummaryTokens, candidates)
	if err != nil {
		return err
	}
	baseline = keepRuntimeBaseline(baseline, decision.discard)
	exposures.entries = slices.DeleteFunc(exposures.entries, func(entry sdk.ToolExposure) bool {
		_, remove := decision.discard[entry.ID]
		return remove
	})
	summary := decision.text
	if c.config.Images {
		summary, err = a.summarizeImages(ctx.Window, keep, summary, c.config.SummaryTokens)
		if err != nil {
			return err
		}
	}
	budget := c.config.SummaryTokens
	for round := 0; ; round++ {
		candidate, err := candidateWindow(summary, baseline, reset, exposures.entries)
		if err != nil {
			return err
		}
		prepared, err := ctx.PrepareWindow(candidate)
		if err != nil {
			return err
		}
		after, err := c.measure(ctx, prepared, false)
		if err != nil {
			return fmt.Errorf("compaction: verify replacement: %w", err)
		}
		if after.Tokens <= c.config.TargetTokens {
			afterTokens = after.Tokens
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := ctx.Editor.Replace(candidate); err != nil {
				return err
			}
			a.logger.InfoContext(ctx, "compaction completed", "before_tokens", before.Tokens, "after_tokens", after.Tokens, "accuracy", after.Accuracy, "source", after.Source, "retained_messages", len(keep), "summary_calls", a.calls, "input_tokens", a.usage.InputTokens, "output_tokens", a.usage.OutputTokens, "total_tokens", a.usage.TotalTokens, "duration", time.Since(started))
			return nil
		}
		if round == 3 {
			return errors.New("compaction: replacement cannot fit target after three tightening rounds")
		}
		a.logger.DebugContext(ctx, "tightening summary", "round", round+1, "tokens", after.Tokens)
		budget = max(1, budget/2)
		tighter, err := a.summarize(strings.NewReader(summary), budget, nil)
		if err != nil {
			return err
		}
		summary = tighter.text
		if round > 0 {
			reduced := reduceRetention(keep, protected)
			if len(reduced) < len(keep) {
				keep = reduced
				reset, err = a.reset(keep)
				if errors.Is(err, model.ErrToolExposureResetUnsafe) {
					a.logger.DebugContext(ctx, "compaction deferred", "reason", err)
					return nil
				}
				if err != nil {
					return err
				}
				a.logger.DebugContext(ctx, "reduced retention", "messages", len(keep))
			}
		}
	}
}

func (a *attempt) reset(entries []sdk.ContextMessage) ([]sdk.ContextMessage, error) {
	messages := make([]model.Message, 0, len(entries))
	for _, entry := range entries {
		if !isRuntimeControl(entry) {
			messages = append(messages, entry.Message)
		}
	}
	if resetter, ok := a.callback.Agent.Parameters.Model.(model.ContextResetter); ok {
		reset, err := resetter.ResetContext(a.callback, messages)
		if err != nil {
			return nil, fmt.Errorf("compaction: reset provider context: %w", err)
		}
		if len(reset) != len(messages) {
			return nil, errors.New("compaction: provider reset changed message count")
		}
		messages = reset
	} else {
		for i, m := range messages {
			if !m.Replay().Empty() {
				return nil, errors.New("compaction: model cannot reset opaque provider context")
			}
			messages[i] = m.WithoutReasoning()
		}
	}
	reset := make([]sdk.ContextMessage, len(entries))
	for i, entry := range entries {
		if !isRuntimeControl(entry) {
			entry.Message = messages[0]
			messages = messages[1:]
		}
		reset[i] = entry
	}
	return reset, nil
}

func candidateWindow(summary string, baseline, reset []sdk.ContextMessage, exposures []sdk.ToolExposure) (sdk.ContextWindow, error) {
	out := sdk.ContextWindowInput{
		Messages:          make([]sdk.ContextMessage, 1, len(baseline)+len(reset)+1),
		ToolExposures:     exposures,
		ResetToolTimeline: true,
	}
	out.Messages[0].Message = model.NewMessage(model.MessageInput{Role: model.User, Text: "[Conversation checkpoint]\n" + summary})
	out.Messages[0].Kind = checkpointKind
	out.Messages = append(out.Messages, baseline...)
	out.Messages = append(out.Messages, reset...)
	built := sdk.NewContextWindow(out)
	if _, err := built.UnitCursor(); err != nil {
		return sdk.ContextWindow{}, err
	}
	return built, nil
}
