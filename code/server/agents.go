package server

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func (s *Server) agents() []api.ProjectAgent {
	s.mu.Lock()
	sessions := make([]*sdk.Session, 0, len(s.sessions))
	for _, h := range s.sessions {
		sessions = append(sessions, h.session)
	}
	s.mu.Unlock()

	out := make([]api.ProjectAgent, 0)
	for _, session := range sessions {
		for _, info := range session.Agents() {
			agent, ok := session.Agent(info.ID)
			if !ok || agent.Closed() {
				continue
			}
			inbox := agent.Inbox()
			if inbox == "" {
				continue
			}
			out = append(out, api.ProjectAgent{
				ID: info.ID, SessionID: info.SessionID, ParentID: info.ParentID,
				Name: info.Name, Description: info.Description, Status: string(info.Status),
				Residency: "loaded", Inbox: string(inbox),
			})
		}
	}
	slices.SortFunc(out, func(a, b api.ProjectAgent) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func (s *Server) listAgents(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, s.agents())
}

type listAgentsTool struct{ server *Server }

func (t listAgentsTool) Definition() tool.Definition {
	return tool.Definition{
		Name: "list_agents", Description: "List project agents and their inbox addresses.",
		Parameters:   map[string]any{"type": "object", "additionalProperties": false},
		OutputSchema: map[string]any{"type": "object"},
	}
}

func (t listAgentsTool) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	if err := ctx.Err(); err != nil {
		return tool.Result{}, err
	}
	if err := tool.DecodeArguments(raw, &struct{}{}); err != nil {
		return tool.Result{}, err
	}
	data, err := json.Marshal(struct {
		Agents []api.ProjectAgent `json:"agents"`
	}{Agents: t.server.agents()})
	return tool.Result{Data: data}, err
}
