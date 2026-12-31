package telemetry

import "github.com/tfukaza/zenloop/sdk/model"

// Usage converts provider token accounting to tracing measurements.
func Usage(u model.Usage) map[string]float64 {
	m := map[string]float64{"model.input_tokens": float64(u.InputTokens), "model.output_tokens": float64(u.OutputTokens), "model.total_tokens": float64(u.TotalTokens)}
	if u.CachedInputTokens != nil {
		m["model.cached_input_tokens"] = float64(*u.CachedInputTokens)
	}
	if u.CacheWriteTokens != nil {
		m["model.cache_write_tokens"] = float64(*u.CacheWriteTokens)
	}
	if u.ReasoningTokens != nil {
		m["model.reasoning_tokens"] = float64(*u.ReasoningTokens)
	}
	if u.ToolUseInputTokens != nil {
		m["model.tool_use_input_tokens"] = float64(*u.ToolUseInputTokens)
	}
	return m
}
