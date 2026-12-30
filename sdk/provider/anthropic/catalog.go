package anthropic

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
	ID        string `json:"id"`
	MaxInput  int64  `json:"max_input_tokens"`
	MaxOutput int64  `json:"max_tokens"`
}

func (entry catalogEntry) info() (model.ModelInfo, error) {
	if entry.ID == "" {
		return model.ModelInfo{}, fmt.Errorf("anthropic: model metadata is missing id")
	}
	return model.ModelInfo{
		ID: entry.ID, ContextWindowTokens: max(0, entry.MaxInput),
		MaxOutputTokens: max(0, entry.MaxOutput), SharesContextWithOutput: true,
	}, nil
}

// ListModels returns the Claude models visible to the configured client.
func (c *Client) ListModels(ctx context.Context) ([]model.ModelInfo, error) {
	transport := c.transport()
	path := "v1/models"
	var models []model.ModelInfo
	seen := make(map[string]bool)
	for {
		body, err := transport.Get(ctx, path)
		if err != nil {
			return nil, err
		}
		var page struct {
			Data    []catalogEntry `json:"data"`
			HasMore bool           `json:"has_more"`
			LastID  string         `json:"last_id"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("anthropic: decode model catalog: %w", err)
		}
		for _, entry := range page.Data {
			info, err := entry.info()
			if err != nil {
				return nil, err
			}
			models = append(models, info)
		}
		if !page.HasMore {
			return models, nil
		}
		if page.LastID == "" || seen[page.LastID] {
			return nil, fmt.Errorf("anthropic: model pagination did not advance")
		}
		seen[page.LastID] = true
		path = "v1/models?after_id=" + url.QueryEscape(page.LastID)
	}
}

// ModelInfo returns Claude limits for an ID or alias and reports the resolved ID.
func (c *Client) ModelInfo(ctx context.Context, id string) (model.ModelInfo, error) {
	if id == "" || id == "." || id == ".." || strings.Contains(id, "/") {
		return model.ModelInfo{}, fmt.Errorf("anthropic: invalid model ID %q", id)
	}
	transport := c.transport()
	body, err := transport.Get(ctx, "v1/models/"+url.PathEscape(id))
	if err != nil {
		return model.ModelInfo{}, wire.ModelLookupError(err)
	}
	var entry catalogEntry
	if err := json.Unmarshal(body, &entry); err != nil {
		return model.ModelInfo{}, fmt.Errorf("anthropic: decode model metadata: %w", err)
	}
	return entry.info()
}
