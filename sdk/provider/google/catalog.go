package google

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
	Name      string `json:"name"`
	BaseModel string `json:"baseModelId"`
	MaxInput  int64  `json:"inputTokenLimit"`
	MaxOutput int64  `json:"outputTokenLimit"`
}

func (entry catalogEntry) info() (model.ModelInfo, error) {
	id := strings.TrimPrefix(entry.Name, "models/")
	if id == "" {
		return model.ModelInfo{}, fmt.Errorf("google: model metadata is missing name")
	}
	// Gemini 4 uses a shared window. https://docs.cloud.google.com/gemini-enterprise-agent-platform/models/start/get-started-with-gemini-4
	shared := strings.HasPrefix(id, "gemini-4-") || strings.HasPrefix(strings.TrimPrefix(entry.BaseModel, "models/"), "gemini-4-")
	return model.ModelInfo{
		ID: id, ContextWindowTokens: max(0, entry.MaxInput),
		MaxOutputTokens: max(0, entry.MaxOutput), SharesContextWithOutput: shared,
	}, nil
}

// ListModels returns the Gemini models visible to the configured client.
func (c *Client) ListModels(ctx context.Context) ([]model.ModelInfo, error) {
	transport := c.transport()
	path := "v1beta/models"
	var models []model.ModelInfo
	seen := make(map[string]bool)
	for {
		body, err := transport.Get(ctx, path)
		if err != nil {
			return nil, err
		}
		var page struct {
			Models        []catalogEntry `json:"models"`
			NextPageToken string         `json:"nextPageToken"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("google: decode model catalog: %w", err)
		}
		for _, entry := range page.Models {
			info, err := entry.info()
			if err != nil {
				return nil, err
			}
			models = append(models, info)
		}
		if page.NextPageToken == "" {
			return models, nil
		}
		if seen[page.NextPageToken] {
			return nil, fmt.Errorf("google: model pagination did not advance")
		}
		seen[page.NextPageToken] = true
		path = "v1beta/models?pageToken=" + url.QueryEscape(page.NextPageToken)
	}
}

// ModelInfo returns Gemini limits for a bare model ID or models/ resource name.
func (c *Client) ModelInfo(ctx context.Context, id string) (model.ModelInfo, error) {
	id = strings.TrimPrefix(id, "models/")
	if id == "" || id == "." || id == ".." || strings.Contains(id, "/") {
		return model.ModelInfo{}, fmt.Errorf("google: invalid model ID %q", id)
	}
	transport := c.transport()
	body, err := transport.Get(ctx, "v1beta/models/"+url.PathEscape(id))
	if err != nil {
		return model.ModelInfo{}, wire.ModelLookupError(err)
	}
	var entry catalogEntry
	if err := json.Unmarshal(body, &entry); err != nil {
		return model.ModelInfo{}, fmt.Errorf("google: decode model metadata: %w", err)
	}
	return entry.info()
}
