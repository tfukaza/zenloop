// Package agent prepares agent definitions for the runtime.
package agent

import (
	"fmt"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/internal/runtime"
	"github.com/tfukaza/zenloop/sdk/model"
)

// ResolveParameters snapshots parameters and fills in SDK defaults.
func ResolveParameters(parameters agentctx.AgentParameters) (agentctx.AgentParameters, error) {
	cfg := parameters.Clone()
	if cfg.ResumeOnChildReply == nil {
		cfg.ResumeOnChildReply = new(true)
	}
	if cfg.RunEnd == "" {
		cfg.RunEnd = agentctx.RunEndIdle
	}
	if !cfg.RunEnd.Valid() {
		return cfg, fmt.Errorf("invalid run end action %q", cfg.RunEnd)
	}
	if err := runtime.ValidateSections(cfg.SystemPromptSections); err != nil {
		return cfg, err
	}
	if !cfg.SubagentLifetime.Valid() {
		return cfg, fmt.Errorf("invalid subagent lifetime")
	}
	if cfg.Model == nil {
		return cfg, fmt.Errorf("model is required")
	}
	if cfg.Images {
		if capable, ok := cfg.Model.(model.ImageInput); ok && len(capable.ImageInputFormats()) == 0 {
			return cfg, fmt.Errorf("model adapter does not support image input")
		}
	}
	if cfg.MaxModelCalls == 0 {
		cfg.MaxModelCalls = 32
	}
	if cfg.MaxConcurrentTools == 0 {
		cfg.MaxConcurrentTools = 4
	}
	if cfg.ModelTimeout == 0 {
		cfg.ModelTimeout = 120 * time.Second
	}
	if cfg.ToolTimeout == 0 {
		cfg.ToolTimeout = 60 * time.Second
	}
	if cfg.MaxModelCalls < 1 || cfg.MaxConcurrentTools < 1 || cfg.ModelTimeout < 0 || cfg.ToolTimeout < 0 {
		return cfg, fmt.Errorf("limits and timeouts must be positive")
	}
	return cfg, nil
}
