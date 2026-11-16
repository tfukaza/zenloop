package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

// ResetContext removes stale thinking from copied native content at an explicit
// prefix reset. Manual thinking cannot reset an active tool continuation.
func (m *Model) ResetContext(ctx context.Context, messages []model.Message) ([]model.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var thinking struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(m.options["thinking"], &thinking)
	if thinking.Type == "enabled" && len(messages) > 0 && messages[len(messages)-1].Role() == model.Tool {
		return nil, fmt.Errorf("anthropic: context reset during manual-thinking tool continuation is unsupported")
	}
	out := slices.Clone(messages)
	for i, message := range out {
		message = message.WithoutReasoning()
		native := message.Replay()
		if native.Provider() != "anthropic" {
			reset, err := providerutil.ResetHistory(ctx, []model.Message{message})
			if err != nil {
				return nil, err
			}
			out[i] = reset[0]
			continue
		}
		blocks := make([]model.JSON, 0, native.Blocks().Len())
		for _, block := range native.Blocks().All() {
			var kind struct {
				Type string `json:"type"`
			}
			if err := block.Decode(&kind); err != nil {
				return nil, fmt.Errorf("anthropic: invalid retained content")
			}
			if kind.Type != "thinking" && kind.Type != "redacted_thinking" {
				blocks = append(blocks, block)
			}
		}
		if len(blocks) == 0 {
			return nil, fmt.Errorf("anthropic: context reset leaves an empty retained assistant turn")
		}
		out[i] = message.WithReplay(model.NewReplay(native.Provider(), native.Model(), native.Endpoint(), blocks))
	}

	return out, nil
}
