package chatcompletions

import (
	"encoding/json"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

// readUsage projects Chat Completions token counts and preserves missing detail counters.
func readUsage(raw json.RawMessage, providerID, modelID string, out *model.Response) {
	u := wire.DecodeObject(raw)
	if count := wire.Counter(u["prompt_tokens"]); count != nil {
		out.Usage.InputTokens = *count
		if *count >= 0 {
			out.InputTokenCount = &model.TokenCount{Known: true, Tokens: *count, Provider: providerID, Model: modelID, Source: model.TokenSourceReportedUsage, Accuracy: model.TokenAccuracyReported}
		}
	}
	if count := wire.Counter(u["completion_tokens"]); count != nil {
		out.Usage.OutputTokens = *count
	}
	if count := wire.Counter(u["total_tokens"]); count != nil {
		out.Usage.TotalTokens = *count
	} else {
		out.Usage.TotalTokens = out.Usage.InputTokens + out.Usage.OutputTokens
	}
	cached := wire.DecodeObject(u["prompt_tokens_details"])
	reasoning := wire.DecodeObject(u["completion_tokens_details"])
	out.Usage.CachedInputTokens = usageDetail(cached, "cached_tokens", u["cached_input_tokens"])
	out.Usage.ReasoningTokens = usageDetail(reasoning, "reasoning_tokens", u["reasoning_tokens"])
}

func usageDetail(details map[string]json.RawMessage, key string, fallback json.RawMessage) *int64 {
	if raw, present := details[key]; present {
		return wire.Counter(raw)
	}
	return wire.Counter(fallback)
}
