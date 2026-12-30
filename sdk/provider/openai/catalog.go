package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/internal/wire"
)

type catalogModel struct {
	ID string `json:"id"`
}

// ListModels lists models available on the connection and adds published limits
// for recognized IDs on the official OpenAI API.
func (c *Client) ListModels(ctx context.Context) ([]model.ModelInfo, error) {
	transport := c.transport()
	body, err := transport.Get(ctx, "models")
	if err != nil {
		return nil, err
	}
	var response struct {
		Data []catalogModel `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("openai: decode model list: %w", err)
	}
	if response.Data == nil {
		return nil, fmt.Errorf("openai: model list is missing data")
	}
	direct := c.usesPublishedLimits(transport.BaseURL)
	result := make([]model.ModelInfo, 0, len(response.Data))
	for _, entry := range response.Data {
		if strings.TrimSpace(entry.ID) == "" {
			return nil, fmt.Errorf("openai: model list entry is missing an ID")
		}
		info := model.ModelInfo{ID: entry.ID}
		if direct {
			info = publishedModelInfo(entry.ID)
		}
		result = append(result, info)
	}
	return result, nil
}

// ModelInfo reports published limits without network access for a documented ID
// on the official API. Other IDs are looked up on the configured connection.
func (c *Client) ModelInfo(ctx context.Context, id string) (model.ModelInfo, error) {
	if err := ctx.Err(); err != nil {
		return model.ModelInfo{}, err
	}
	if strings.TrimSpace(id) == "" || id == "." || id == ".." {
		return model.ModelInfo{}, fmt.Errorf("openai: invalid model ID %q", id)
	}
	transport := c.transport()
	if c.usesPublishedLimits(transport.BaseURL) {
		info := publishedModelInfo(id)
		if info.ContextWindowTokens > 0 || info.MaxOutputTokens > 0 {
			return info, nil
		}
	}
	body, err := transport.Get(ctx, "models/"+url.PathEscape(id))
	if err != nil {
		return model.ModelInfo{}, wire.ModelLookupError(err)
	}
	var entry catalogModel
	if err := json.Unmarshal(body, &entry); err != nil {
		return model.ModelInfo{}, fmt.Errorf("openai: decode model info: %w", err)
	}
	if strings.TrimSpace(entry.ID) == "" {
		return model.ModelInfo{}, fmt.Errorf("openai: model info is missing an ID")
	}
	if c.usesPublishedLimits(transport.BaseURL) {
		return publishedModelInfo(entry.ID), nil
	}
	return model.ModelInfo{ID: entry.ID}, nil
}

func (c *Client) transport() wire.HTTP {
	baseURL := c.config.BaseURL
	if baseURL == "" {
		baseURL = officialBaseURL
	}
	return wire.HTTP{
		BaseURL: baseURL, Connection: c.config.Connection, Provider: providerID,
		Client: c.config.HTTPClient, Headers: c.headers,
	}
}

func (c *Client) usesPublishedLimits(baseURL string) bool {
	return c.config.Connection.Gateway == nil && strings.TrimRight(baseURL, "/") == officialBaseURL
}

func publishedModelInfo(id string) model.ModelInfo {
	info := publishedModelLimits[id]
	info.ID = id
	return info
}
