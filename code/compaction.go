package code

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/compaction"
	"github.com/tfukaza/zenloop/sdk/model"
)

// CompactionOverrides patches individual optional policy settings. Model fields
// select a separate summarizer; omission uses the active agent model.
type CompactionOverrides struct {
	Images                   *bool          `yaml:"images"`
	Enabled                  *bool          `yaml:"enabled"`
	InputWindowTokens        *int64         `yaml:"input_window_tokens"`
	TargetTokens             *int64         `yaml:"target_tokens"`
	KeepRecentMessages       *int           `yaml:"keep_recent_messages"`
	SummaryTokens            *int64         `yaml:"summary_tokens"`
	MaxSummaryCalls          *int           `yaml:"max_summary_calls"`
	SummaryInputWindowTokens *int64         `yaml:"summary_input_window_tokens"`
	Timeout                  *time.Duration `yaml:"timeout"`
	Prompt                   *string        `yaml:"prompt"`
	Model                    ModelOverrides `yaml:"model"`
}

type CompactionSettings struct {
	Enabled bool
	Config  compaction.Config
	Model   ModelDefinition
}

func (s *CompactionSettings) merge(o CompactionOverrides) {
	assign(&s.Enabled, o.Enabled)
	assign(&s.Config.Images, o.Images)
	assign(&s.Config.InputWindowTokens, o.InputWindowTokens)
	assign(&s.Config.TargetTokens, o.TargetTokens)
	assign(&s.Config.KeepRecentMessages, o.KeepRecentMessages)
	assign(&s.Config.SummaryTokens, o.SummaryTokens)
	assign(&s.Config.MaxSummaryCalls, o.MaxSummaryCalls)
	assign(&s.Config.SummaryInputWindowTokens, o.SummaryInputWindowTokens)
	assign(&s.Config.Timeout, o.Timeout)
	assign(&s.Config.Prompt, o.Prompt)
	if o.Model.Client != nil && *o.Model.Client != s.Model.Client {
		s.Model.Options = nil
		s.Model.ReasoningEffort = ""
		s.Model.Effort = ""
		s.Model.ThinkingLevel = ""
	}
	assign(&s.Model.Client, o.Model.Client)
	assign(&s.Model.ReasoningEffort, o.Model.ReasoningEffort)
	assign(&s.Model.Effort, o.Model.Effort)
	assign(&s.Model.ThinkingLevel, o.Model.ThinkingLevel)
	assign(&s.Model.ID, o.Model.ID)
	assign(&s.Model.MaxOutputTokens, o.Model.MaxOutputTokens)
	assign(&s.Model.InputContextWindowTokens, o.Model.InputContextWindowTokens)
	if o.Model.Options != nil {
		s.Model.Options = o.Model.Options
	}
}

func (s CompactionSettings) validate() error {
	if !s.Enabled {
		return nil
	}
	validation := s.Config
	if validation.InputWindowTokens == 0 {
		validation.InputWindowTokens = math.MaxInt64 / 4
	}
	if _, err := compaction.New(validation); err != nil {
		return err
	}
	if s.Model.hasSelection() {
		if strings.TrimSpace(s.Model.ID) == "" || s.Model.InputContextWindowTokens < 0 || s.Model.MaxOutputTokens < 0 {
			return errors.New("compaction: separate model requires id and nonnegative input/output limits")
		}
	}
	return nil
}

func BindCompaction(ctx context.Context, cfg Bindings, settings CompactionSettings, configuredWindow int64) (sdk.ManageContextCallback, error) {
	if cfg.ManageContext != nil {
		return cfg.ManageContext, nil
	}
	if !settings.Enabled {
		return nil, nil
	}
	selected := settings.Config
	selected.Logger = cfg.CompactionLogger
	if selected.Logger == nil {
		selected.Logger = cfg.Logger
	}
	if settings.Model.hasSelection() {
		definition := settings.Model
		options, err := snapshotModelOptions(definition.Options)
		if err != nil {
			return nil, err
		}
		definition.Options = options
		if definition.MaxOutputTokens == 0 {
			definition.MaxOutputTokens = 4096
		}
		selector := cfg.ResolveModel
		if selector == nil {
			selector = func(ctx context.Context, d ModelDefinition) (model.Model, error) {
				return SelectModel(ctx, d, cfg.Clients)
			}
		}
		client, err := selector(ctx, definition)
		if err != nil {
			return nil, fmt.Errorf("compaction model: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if client == nil {
			return nil, errors.New("compaction: resolve model callback returned nil")
		}
		selected.Model = client
	}
	return func(c sdk.ContextManagementContext) error {
		effective := selected
		window := inputWindow(c.Agent.Parameters.Model, configuredWindow)
		if effective.InputWindowTokens == 0 {
			if window <= 0 {
				return errors.New("compaction: unknown model input window; set model.input_context_window_tokens, compaction.input_window_tokens, or compaction.Enabled: false")
			}
			effective.InputWindowTokens = window/5*4 + window%5*4/5
		}
		if effective.SummaryInputWindowTokens == 0 {
			if effective.Model != nil {
				effective.SummaryInputWindowTokens = inputWindow(effective.Model, settings.Model.InputContextWindowTokens)
				if effective.SummaryInputWindowTokens <= 0 {
					return errors.New("compaction: unknown summary model input window; set compaction.model.input_context_window_tokens or compaction.summary_input_window_tokens")
				}
			} else if window > 0 {
				effective.SummaryInputWindowTokens = window
			}
		}
		helper, err := compaction.New(effective)
		if err != nil {
			return err
		}
		return helper.Compact(c)
	}, nil
}

func inputWindow(m model.Model, explicit int64) int64 {
	if explicit > 0 {
		return explicit
	}
	if metadata, ok := m.(model.InputContextWindow); ok {
		return metadata.InputContextWindow()
	}
	return 0
}
