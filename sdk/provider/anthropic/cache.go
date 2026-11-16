package anthropic

import (
	"encoding/json"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

// applyPromptCache annotates request-owned transport values only. Temporary
// notices stay outside the cached prefix; counting never calls this method.
func (m *Model) applyPromptCache(fields map[string]any, hasTemporary bool, persistentMessages int) {
	if len(m.cacheControl) == 0 {
		return
	}
	if !hasTemporary {
		fields["cache_control"] = m.cacheControl
		return
	}
	messages, _ := fields["messages"].([]any)
	for i := persistentMessages - 1; i >= 0; i-- {
		blocks := messages[i].(map[string]any)["content"].([]any)
		if markCacheBlock(blocks, m.cacheControl) {
			return
		}
	}
	if system, ok := fields["system"].([]any); ok && markCacheBlock(system, m.cacheControl) {
		return
	}
	if tools, ok := fields["tools"].([]functionTool); ok && len(tools) > 0 {
		tools[len(tools)-1].CacheControl = m.cacheControl
	}
}

func markCacheBlock(blocks []any, control json.RawMessage) bool {
	for i := len(blocks) - 1; i >= 0; i-- {
		switch block := blocks[i].(type) {
		case map[string]any:
			kind, _ := block["type"].(string)
			eligible := kind == "tool_use" || kind == "tool_result"
			if kind == "text" {
				text, ok := block["text"].(model.PreparedText)
				eligible = ok && !text.Empty()
			}
			if eligible {
				block["cache_control"] = control
				return true
			}
		case model.JSON:
			var fields map[string]json.RawMessage
			if block.Decode(&fields) != nil {
				continue
			}
			kind := providerutil.String(fields["type"])
			eligible := kind == "tool_use" || kind == "tool_result" || kind == "text" && providerutil.String(fields["text"]) != ""
			if eligible {
				fields["cache_control"] = control
				blocks[i] = fields
				return true
			}
		}
	}
	return false
}
