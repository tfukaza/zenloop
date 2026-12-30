package typesafe

import (
	"context"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
)

// ListModels returns TypeSafe's documented System One models without I/O.
// These are default per-request limits. TypeSafe does not publish an output cap.
func (c *Client) ListModels(ctx context.Context) ([]model.ModelInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.config.Connection.Gateway != nil || strings.TrimRight(c.config.BaseURL, "/") != officialBaseURL {
		return nil, nil
	}
	// https://docs.typesafe.ai/models
	return []model.ModelInfo{
		{ID: "jev-1.14.0", ContextWindowTokens: 64000},
		{ID: "jev-1.13.0", ContextWindowTokens: 64000},
	}, nil
}

// ModelInfo returns the documented limits for a System One ID or alias.
func (c *Client) ModelInfo(ctx context.Context, id string) (model.ModelInfo, error) {
	models, err := c.ListModels(ctx)
	if err != nil {
		return model.ModelInfo{}, err
	}
	if id == "jev-latest" || id == "jev-preview" {
		id = "jev-1.14.0"
	}
	for _, info := range models {
		if info.ID == id {
			return info, nil
		}
	}
	return model.ModelInfo{}, fmt.Errorf("typesafe: model %q: %w", id, model.ErrModelNotFound)
}
