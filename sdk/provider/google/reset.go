package google

import (
	"context"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

// ResetContext starts a new prefix for portable histories. Retained native
// thought blocks cannot be discarded safely under Interactions' stateless
// replay contract, so those histories require a different context policy.
func (m *Model) ResetContext(ctx context.Context, messages []model.Message) ([]model.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, message := range messages {
		native := message.Replay()
		if native.Provider() != "google" {
			continue
		}
		for _, step := range native.Blocks().All() {
			var kind struct {
				Type string `json:"type"`
			}
			if err := step.Decode(&kind); err != nil {
				return nil, fmt.Errorf("google: invalid retained replay")
			}
			if kind.Type == "thought" {
				return nil, fmt.Errorf("google: context reset with retained native thoughts is unsupported")
			}
		}
	}
	return providerutil.ResetHistory(ctx, messages)
}
