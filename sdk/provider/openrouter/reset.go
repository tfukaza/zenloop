package openrouter

import (
	"context"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

// ResetContext explicitly starts a new prefix using visible text and tool exchanges.
// Native reasoning/replay is discarded only in this returned copy.
func (m *Model) ResetContext(ctx context.Context, messages []model.Message) ([]model.Message, error) {
	return providerutil.ResetHistory(ctx, messages)
}
