package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/internal/sessionstate"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/work"
)

func (s *Server) openSession(saved *sessionstate.Saved) (session *sdk.Session, cleanup func() error, err error) {
	cfg := s.sessionConfig()
	options := s.openOptions()
	options.Persist = true
	if saved != nil {
		options.Recipe = saved.Recipe
	}
	setup, recipe, closeResources, err := codeyaml.OpenSession(s.ctx, cfg, options)
	if err != nil {
		return nil, nil, err
	}
	if saved == nil {
		session, err = s.store.Create(s.ctx, recipe, setup)
	} else {
		session, err = s.store.Restore(s.ctx, saved, setup)
	}
	if err != nil {
		return nil, nil, errors.Join(err, closeResources())
	}
	return session, closeResources, nil
}

func (s *Server) restore(w http.ResponseWriter, r *http.Request) {
	if err := decode(w, r, &struct{}{}); err != nil {
		failure(w, 400, err)
		return
	}
	id := r.PathValue("session")
	s.mu.Lock()
	if s.closing || s.sessions[id] != nil || s.restoring[id] {
		s.mu.Unlock()
		failure(w, 409, fmt.Errorf("session is already loaded, restoring, or closing"))
		return
	}
	s.restoring[id] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.restoring, id)
		s.mu.Unlock()
	}()
	v, err := s.store.Get(id)
	if err != nil {
		savedError(w, err)
		return
	}
	session, cleanup, err := s.openSession(&v)
	if err == nil {
		err = s.host(session, cleanup, "")
	}
	if err != nil {
		failure(w, 422, err)
		return
	}
	write(w, 200, s.savedDTO(v, true))
}

func savedError(w http.ResponseWriter, err error) {
	if errors.Is(err, os.ErrNotExist) {
		failure(w, 404, fmt.Errorf("unknown session"))
		return
	}
	failure(w, 500, err)
}

func (s *Server) committed(id string) (sessionstate.Saved, bool, error) {
	s.mu.Lock()
	h := s.sessions[id]
	loaded := h != nil
	s.mu.Unlock()
	v, err := s.store.Get(id)
	if !loaded {
		v.Interrupt()
	}
	return v, loaded, err
}

func (s *Server) readCommitted(w http.ResponseWriter, r *http.Request) (sessionstate.Saved, bool, bool) {
	v, loaded, err := s.committed(r.PathValue("session"))
	if err != nil {
		savedError(w, err)
	}
	return v, loaded, err == nil
}

func savedAgentDTO(agent sdk.AgentCheckpoint) api.Agent {
	return api.Agent{ID: agent.ID, Name: agent.Name, ParentID: agent.ParentID, Status: string(agent.Status), ActiveTaskID: agent.ActiveTaskID, Model: agent.Model}
}

func (s *Server) agentResidency(sessionID string, out api.Agent) api.Agent {
	out.Residency = "saved"
	s.mu.Lock()
	hosted := s.sessions[sessionID]
	s.mu.Unlock()
	if hosted == nil {
		return out
	}
	out.Residency = "loaded"
	if agent, ok := hosted.session.Agent(out.ID); ok {
		snapshot := agent.Snapshot()
		if snapshot.Hibernated {
			out.Residency = "hibernated"
		}
		out.ResidencyError = snapshot.ResidencyError
	}
	return out
}

func (s *Server) savedDTO(v sessionstate.Saved, loaded bool) api.Session {
	residency := "saved"
	if loaded {
		residency = "loaded"
	}
	out := api.Session{ID: v.ID, RootAgentID: v.ID, Closed: !loaded, Residency: residency, Agents: []api.Agent{}, Tasks: []api.Task{}, Background: []api.Work{}}
	for _, a := range v.State.Agents {
		if a.Status != sdk.AgentDeleting && a.Status != sdk.AgentDeleted {
			out.Agents = append(out.Agents, s.agentResidency(v.ID, savedAgentDTO(a)))
		}
	}
	for _, task := range v.State.Tasks {
		out.Tasks = append(out.Tasks, api.Task{ID: task.Info.ID, AgentID: task.Info.AgentID, Status: string(task.Status)})
		if task.Info.InvokedByAgentID != "" {
			out.Background = append(out.Background, savedWorkDTO(task.Info))
		}
	}
	for _, item := range v.State.Work {
		out.Background = append(out.Background, savedWorkDTO(item.Info))
	}
	return out
}

func savedReceipt(op sdk.OperationCheckpoint) api.Receipt {
	u := "normal"
	if op.Urgency == messaging.Urgent {
		u = "urgent"
	}
	return api.Receipt{
		OperationID: string(op.ID), Status: op.Status, TaskID: op.TaskID, Error: op.Error,
		Input: &api.MessageInput{Text: op.Input.Text, Content: op.Input.Content, Urgency: u},
	}
}

func (s *Server) inspectAgent(w http.ResponseWriter, r *http.Request) {
	v, _, ok := s.readCommitted(w, r)
	if !ok {
		return
	}
	id := r.PathValue("agent")
	for _, a := range v.State.Agents {
		if a.ID != id || a.Status == sdk.AgentDeleting || a.Status == sdk.AgentDeleted {
			continue
		}
		out := api.AgentDetail{Agent: s.agentResidency(v.ID, savedAgentDTO(a)), Messages: []api.ContextMessage{}, QueuedMessages: []api.QueuedMessage{}}
		for _, message := range a.Messages {
			value, err := json.Marshal(message.Message)
			if err != nil {
				failure(w, 500, err)
				return
			}
			out.Messages = append(out.Messages, api.ContextMessage{ID: string(message.ID), Kind: message.Kind, Message: value})
		}
		for _, operationID := range v.OperationOrder {
			op := v.Operations[operationID]
			if op.AgentID != id {
				continue
			}
			in := savedReceipt(op).Input
			message := api.QueuedMessage{ID: string(op.ID), Text: in.Text, Content: in.Content, Urgency: in.Urgency}
			switch op.Status {
			case "pending":
				out.QueuedMessages = append(out.QueuedMessages, message)
			case "interrupted":
				out.InterruptedMessages = append(out.InterruptedMessages, message)
			}
		}
		write(w, 200, out)
		return
	}
	failure(w, 404, fmt.Errorf("unknown agent"))
}

func savedWorkDTO(info work.Info) api.Work {
	return api.Work{ID: info.ID, Kind: string(info.Kind), Name: info.Name, AgentID: info.AgentID, InvokedByAgentID: info.InvokedByAgentID, Status: string(info.Status)}
}

func (s *Server) inspectWork(w http.ResponseWriter, r *http.Request) {
	v, _, ok := s.readCommitted(w, r)
	if !ok {
		return
	}
	id := r.PathValue("work")
	for _, task := range v.State.Tasks {
		if task.Info.ID == id {
			out := savedWorkDTO(task.Info)
			out.Status, out.Error = string(task.Status), task.Error
			if task.Info.Status != work.Running {
				out.Output, _ = json.Marshal(task.Result)
			}
			write(w, 200, out)
			return
		}
	}
	for _, item := range v.State.Work {
		if item.Info.ID == id {
			out := savedWorkDTO(item.Info)
			out.Error = item.Error
			if item.Info.Status != work.Running {
				out.Output, _ = json.Marshal(item.Result)
			}
			write(w, 200, out)
			return
		}
	}
	failure(w, 404, fmt.Errorf("unknown work"))
}

func (s *Server) listDefinitions(w http.ResponseWriter, r *http.Request) {
	list := func() ([]api.Definition, error) { return codeyaml.ListDefinitions(r.Context(), s.cfg.WorkingDir) }
	if s.placement != nil {
		list = func() ([]api.Definition, error) { return s.placement.ListDefinitions(r.Context()) }
	}
	definitions, err := list()
	if err != nil {
		failure(w, http.StatusUnprocessableEntity, err)
		return
	}
	write(w, http.StatusOK, definitions)
}
