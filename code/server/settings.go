package server

import (
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/tfukaza/zenloop/code/api"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
)

func (s *Server) registerSettings(mux *http.ServeMux) {
	mux.HandleFunc("GET "+api.Prefix+"/settings", s.projectSettings)
	mux.HandleFunc("GET "+api.Prefix+"/sessions/{session}/agents/{agent}/settings", s.agentSettings)
	mux.HandleFunc("POST "+api.Prefix+"/sessions/{session}/agents/{agent}/reload", s.reloadSettings)
}

func (s *Server) projectSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := codeyaml.InspectProject(r.Context(), s.cfg.WorkingDir, nil, s.placement)
	if err != nil {
		failure(w, http.StatusUnprocessableEntity, fmt.Errorf("could not read project settings. Check .zenloop configuration for errors"))
		return
	}
	write(w, http.StatusOK, settings)
}

func (s *Server) readAgentSettings(w http.ResponseWriter, r *http.Request) (api.AgentSettings, bool, bool) {
	sessionID := r.PathValue("session")
	agents, err := s.store.AgentMetadata(r.Context(), sessionID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			failure(w, http.StatusNotFound, fmt.Errorf("unknown session"))
		} else {
			failure(w, http.StatusInternalServerError, fmt.Errorf("committed agent settings could not be read"))
		}
		return api.AgentSettings{}, false, false
	}
	id := r.PathValue("agent")
	for _, agent := range agents {
		if agent.ID != id || agent.Status == sdk.AgentDeleting || agent.Status == sdk.AgentDeleted {
			continue
		}
		settings, err := codeyaml.InspectAgent(sessionID, agent)
		if err != nil {
			failure(w, http.StatusInternalServerError, fmt.Errorf("committed agent settings are invalid"))
			return api.AgentSettings{}, false, false
		}
		s.mu.Lock()
		loaded := s.sessions[sessionID] != nil
		s.mu.Unlock()
		return settings, loaded, true
	}
	failure(w, http.StatusNotFound, fmt.Errorf("unknown agent"))
	return api.AgentSettings{}, false, false
}

func (s *Server) agentSettings(w http.ResponseWriter, r *http.Request) {
	if settings, _, ok := s.readAgentSettings(w, r); ok {
		write(w, http.StatusOK, settings)
	}
}

func (s *Server) reloadSettings(w http.ResponseWriter, r *http.Request) {
	if err := decode(w, r, &struct{}{}); err != nil {
		failure(w, http.StatusBadRequest, err)
		return
	}
	settings, loaded, ok := s.readAgentSettings(w, r)
	if !ok {
		return
	}
	if !loaded || settings.Pinned {
		failure(w, http.StatusConflict, fmt.Errorf("reload requires loaded, unpinned settings"))
		return
	}
	h := s.writableSession(w, r)
	if h == nil {
		return
	}
	agent, ok := h.session.Agent(settings.AgentID)
	if !ok {
		failure(w, http.StatusNotFound, fmt.Errorf("unknown agent"))
		return
	}
	op, err := agent.Reload(r.Context())
	if err != nil {
		failure(w, http.StatusConflict, err)
		return
	}
	if _, err := op.Wait(r.Context()); err != nil {
		switch {
		case errors.Is(err, sdk.ErrCheckpoint):
			failure(w, http.StatusInternalServerError, fmt.Errorf("could not commit the configuration reload"))
		case r.Context().Err() != nil:
			failure(w, http.StatusRequestTimeout, fmt.Errorf("stopped waiting for the configuration reload"))
		default:
			failure(w, http.StatusUnprocessableEntity, fmt.Errorf("configuration reload rejected. Check .zenloop configuration for errors"))
		}
		return
	}
	s.agentSettings(w, r)
}
