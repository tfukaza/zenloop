package openrouter

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

type catalogEntry struct {
	ID          string `json:"id"`
	TopProvider struct {
		ContextLength int64 `json:"context_length"`
		MaxOutput     int64 `json:"max_completion_tokens"`
	} `json:"top_provider"`
}

func (entry catalogEntry) info() (model.ModelInfo, error) {
	if entry.ID == "" {
		return model.ModelInfo{}, fmt.Errorf("openrouter: model metadata is missing id")
	}
	return model.ModelInfo{
		ID: entry.ID, ContextWindowTokens: max(0, entry.TopProvider.ContextLength),
		MaxOutputTokens: max(0, entry.TopProvider.MaxOutput), SharesContextWithOutput: true,
	}, nil
}

// ListModels returns OpenRouter's advertised top-provider limits.
// Individual routes can have different limits.
func (c *Client) ListModels(ctx context.Context) ([]model.ModelInfo, error) {
	transport := c.transport()
	body, err := transport.Get(ctx, "models")
	if err != nil {
		return nil, err
	}
	var response struct {
		Data []catalogEntry `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("openrouter: decode model catalog: %w", err)
	}
	if response.Data == nil {
		return nil, fmt.Errorf("openrouter: model catalog is missing data")
	}
	models := make([]model.ModelInfo, 0, len(response.Data))
	for _, entry := range response.Data {
		info, err := entry.info()
		if err != nil {
			return nil, err
		}
		models = append(models, info)
	}
	return models, nil
}

// ModelInfo returns OpenRouter's advertised top-provider limits for a model or alias.
func (c *Client) ModelInfo(ctx context.Context, id string) (model.ModelInfo, error) {
	author, slug, ok := strings.Cut(id, "/")
	if !ok || author == "" || author == "." || author == ".." || slug == "" || slug == "." || slug == ".." || strings.Contains(slug, "/") {
		return model.ModelInfo{}, fmt.Errorf("openrouter: invalid model ID %q, expected author/slug", id)
	}
	transport := c.transport()
	body, err := transport.Get(ctx, "model/"+url.PathEscape(author)+"/"+url.PathEscape(slug))
	if err != nil {
		return model.ModelInfo{}, wire.ModelLookupError(err)
	}
	var response struct {
		Data catalogEntry `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return model.ModelInfo{}, fmt.Errorf("openrouter: decode model metadata: %w", err)
	}
	return response.Data.info()
}
