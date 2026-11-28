// Package recipe defines standalone, unbound agent recipes.
package recipe

import (
	"github.com/tfukaza/zenloop/sdk"
	"time"
)

// AgentConfigUpdate distinguishes omitted settings from explicitly supplied values.
// Supplied lists replace inherited lists, and nested model/limit fields merge.
// SystemPrompt is a root-config field; Markdown agent bodies provide child prompts.
type AgentConfigUpdate struct {
	Images *bool `yaml:"images"`
	// ReplaceCompaction explicitly replaces the complete runtime compaction policy.
	ReplaceCompaction *CompactionOverrides  `yaml:"-"`
	Policy            *sdk.CapabilityPolicy `yaml:"policy"`
	Capabilities      sdk.CapabilityUpdate  `yaml:"capabilities"`
	// OutputSchema replaces this agent's result schema; it is not inherited by children.
	OutputSchema     *map[string]any               `yaml:"output_schema"`
	DeleteOnTaskEnd  *bool                         `yaml:"delete_on_task_end"`
	Name             *string                       `yaml:"name"`
	Description      *string                       `yaml:"description"`
	Model            ModelOverrides                `yaml:"model"`
	SystemPrompt     *string                       `yaml:"system_prompt"`
	DeferredTools    *[]string                     `yaml:"deferred_tools"`
	Tools            *[]string                     `yaml:"tools"`
	Skills           *[]string                     `yaml:"skills"`
	Subagents        *[]string                     `yaml:"subagents"`
	Limits           LimitsOverrides               `yaml:"limits"`
	Execution        map[string]ExecutionOverrides `yaml:"execution"`
	SubagentLifetime *string                       `yaml:"subagent_lifetime"`
	Compaction       CompactionOverrides           `yaml:"compaction"`
}

// ModelOverrides supplies individual model fields without replacing their siblings.
type ModelOverrides struct {
	ReasoningEffort          *string `yaml:"reasoning_effort"`
	Effort                   *string `yaml:"effort"`
	ThinkingLevel            *string `yaml:"thinking_level"`
	Options                  any     `yaml:"options"`
	Client                   *string `yaml:"client"`
	ID                       *string `yaml:"id"`
	MaxOutputTokens          *int    `yaml:"max_output_tokens"`
	InputContextWindowTokens *int64  `yaml:"input_context_window_tokens"`
}

// LimitsOverrides supplies individual execution limits. Durations use Go syntax.
type LimitsOverrides struct {
	MaxModelCalls      *int           `yaml:"max_model_calls"`
	MaxConcurrentTools *int           `yaml:"max_concurrent_tools"`
	ModelTimeout       *time.Duration `yaml:"model_timeout"`
	ToolTimeout        *time.Duration `yaml:"tool_timeout"`
}

// ExecutionOverrides patches execution policy fields for one named built-in tool.
type ExecutionOverrides struct {
	Mode     *string        `yaml:"mode"`
	Lifetime *string        `yaml:"lifetime"`
	Timeout  *time.Duration `yaml:"timeout"`
}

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
