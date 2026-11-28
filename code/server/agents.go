package server

import (
	"net/http"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/internal/agentdirectory"
	"github.com/tfukaza/zenloop/sdk"
)

func (s *Server) agents() []api.ProjectAgent {
	s.mu.Lock()
	sessions := make([]*sdk.Session, 0, len(s.sessions))
	for _, h := range s.sessions {
		sessions = append(sessions, h.session)
	}
	s.mu.Unlock()

	return agentdirectory.Snapshot(sessions)
}

func (s *Server) listAgents(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, s.agents())
}
