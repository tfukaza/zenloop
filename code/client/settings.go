package client

import (
	"context"
	"net/http"

	"github.com/tfukaza/zenloop/code/api"
)

// ProjectSettings inspects declared models, project limits, and credential status.
func (c *Client) ProjectSettings(ctx context.Context) (api.ProjectSettings, error) {
	return receive[api.ProjectSettings](ctx, c, http.MethodGet, "/settings", nil)
}

// AgentSettings reads the committed settings of an agent without waking it.
func (c *Client) AgentSettings(ctx context.Context, session, agent string) (api.AgentSettings, error) {
	return receive[api.AgentSettings](ctx, c, http.MethodGet, agentPath(session, agent)+"/settings", nil)
}

// ReloadSettings submits a YAML reload and waits until it commits or is rejected.
func (c *Client) ReloadSettings(ctx context.Context, session, agent string) (api.AgentSettings, error) {
	return receive[api.AgentSettings](ctx, c, http.MethodPost, agentPath(session, agent)+"/reload", struct{}{})
}
