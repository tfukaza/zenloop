package testkit

import (
	"context"

	"github.com/tfukaza/zenloop/sdk/model"
)

// CountingModel is a ModelFunc that also reports input-token counts.
type CountingModel struct {
	ModelFunc
	Count func(context.Context, model.Request) (model.TokenCount, error)
}

func (m CountingModel) CountInputTokens(ctx context.Context, request model.Request) (model.TokenCount, error) {
	return m.Count(ctx, request)
}
