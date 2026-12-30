package inception

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/model"
)

// ListModels returns the Mercury chat completion models visible to the client.
func (c *Client) ListModels(ctx context.Context) ([]model.ModelInfo, error) {
	transport := c.transport()
	body, err := transport.Get(ctx, "chat/completions/models")
	if err != nil {
		return nil, err
	}
	var response struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int64  `json:"context_length"`
			MaxOutput     int64  `json:"max_output_length"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("inception: decode model catalog: %w", err)
	}
	if response.Data == nil {
		return nil, fmt.Errorf("inception: model catalog is missing data")
	}
	models := make([]model.ModelInfo, 0, len(response.Data))
	for _, entry := range response.Data {
		if entry.ID == "" {
			return nil, fmt.Errorf("inception: model metadata is missing id")
		}
		models = append(models, model.ModelInfo{
			ID: entry.ID, ContextWindowTokens: max(0, entry.ContextLength),
			MaxOutputTokens: max(0, entry.MaxOutput), SharesContextWithOutput: true,
		})
	}
	return models, nil
}

// ModelInfo returns the limits advertised for a Mercury chat completion model.
func (c *Client) ModelInfo(ctx context.Context, id string) (model.ModelInfo, error) {
	models, err := c.ListModels(ctx)
	if err != nil {
		return model.ModelInfo{}, err
	}
	for _, info := range models {
		if info.ID == id {
			return info, nil
		}
	}
	return model.ModelInfo{}, fmt.Errorf("inception: model %q: %w", id, model.ErrModelNotFound)
}
