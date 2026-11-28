package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/internal/agentdirectory"
	"github.com/tfukaza/zenloop/code/internal/runs"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
)

type runClaim struct {
	id, fingerprint string
	ready           chan struct{}
}

func (s *Server) recoverRuns() error {
	ids, err := s.store.IDs()
	if err != nil {
		return err
	}
	for _, id := range ids {
		run, key, fingerprint, err := s.store.RecoverRun(s.ctx, id)
		if err != nil {
			return err
		}
		if run.ID == "" {
			continue
		}
		s.runIDs[id] = true
		if s.modelRuns != nil {
			s.modelRuns.Recover(run, fingerprint)
		}
		if key != "" {
			s.runKeys[key] = runClaim{id: id, fingerprint: fingerprint}
		}

	}
	return nil
}

func (s *Server) submitRun(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" || len(key) > 256 {
		failure(w, 400, fmt.Errorf("Idempotency-Key must contain 1 to 256 bytes"))
		return
	}
	var input api.RunRequest
	if err := decodeLimit(w, r, &input, s.cfg.MaxRequestBytes); err != nil {
		failure(w, 400, err)
		return
	}
	request, fingerprint, err := runs.Request(input)
	if err != nil {
		failure(w, 400, err)
		return
	}

	for {
		s.runMu.Lock()
		claim, exists := s.runKeys[key]
		if !exists {
			s.runKeys[key] = runClaim{fingerprint: fingerprint, ready: make(chan struct{})}
		}
		s.runMu.Unlock()
		if !exists {
			break
		}
		if claim.fingerprint != fingerprint {
			failure(w, 409, fmt.Errorf("idempotency key already selects a different request"))
			return
		}
		if claim.ready == nil {
			s.writeRun(w, r, claim.id, 200)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-claim.ready:
		}
	}
	publish := func(id string) {
		s.runMu.Lock()
		claim := s.runKeys[key]
		if id == "" {
			delete(s.runKeys, key)
		} else {
			s.runKeys[key] = runClaim{id: id, fingerprint: fingerprint}
		}
		close(claim.ready)
		s.runMu.Unlock()
	}

	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		publish("")
		failure(w, 503, fmt.Errorf("worker is closing"))
		return
	}
	s.workers.Add(1)
	s.mu.Unlock()

	cfg := s.sessionConfig()
	execution, err := runs.Open(s.ctx, cfg, s.openOptions(), s.store, request, key, fingerprint, s.notify)
	if err != nil {
		s.workers.Done()
		publish("")
		failure(w, 422, err)
		return
	}
	id := execution.Session.ID()
	if s.modelRuns != nil {
		execution.JoinClosedCaller = s.modelRuns.JoinCaller
	}
	ctx, cancel := context.WithCancelCause(s.ctx)
	if err := s.hostModelRun(execution, cancel); err != nil {
		cancel(nil)
		_, commitErr := execution.InterruptAdmission()
		s.workers.Done()
		publish(id)
		failure(w, 503, errors.Join(err, commitErr))
		return
	}
	go func() {
		defer s.workers.Done()
		defer cancel(nil)
		_, err := execution.Run(ctx)
		s.settleRun(id, err)
	}()
	publish(id)
	s.writeRun(w, r, id, 201)
}

func (s *Server) writeRun(w http.ResponseWriter, r *http.Request, id string, status int) {
	run, err := runs.Read(r.Context(), s.store, id)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			failure(w, 404, fmt.Errorf("unknown run"))
			return
		}
		failure(w, 500, err)
		return
	}
	write(w, status, run)
}

func (s *Server) inspectRun(w http.ResponseWriter, r *http.Request) {
	s.writeRun(w, r, r.PathValue("run"), 200)
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	s.runMu.Lock()
	ids := make([]string, 0, len(s.runIDs))
	for id := range s.runIDs {
		ids = append(ids, id)
	}
	s.runMu.Unlock()
	list, err := runs.List(r.Context(), s.store, ids)
	if err != nil {
		failure(w, 500, err)
		return
	}
	write(w, 200, list)
}

func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("run")
	s.runMu.Lock()
	cancel := s.runActive[id]
	if cancel != nil {
		cancel(context.Canceled)
	}
	s.runMu.Unlock()
	s.writeRun(w, r, id, 200)
}

func (s *Server) openOptions() codeyaml.OpenOptions {
	return codeyaml.OpenOptions{ToolContainer: s.placement, OpenMCP: s.cfg.OpenMCP}
}

func (s *Server) sessionConfig() codeyaml.SessionConfig {
	cfg := codeyaml.SessionConfig{RootedWorkspace: s.placement != nil, WorkingDir: s.cfg.WorkingDir, Messaging: s.broker, ResolveModel: s.cfg.ResolveModel, Tools: agentdirectory.Tools(s.agents)}
	if s.modelRuns != nil {
		cfg.ModelRuns = s.modelRuns.Tools()
	}
	return cfg
}

func (s *Server) hostModelRun(execution *runs.Execution, cancel context.CancelCauseFunc) error {
	id := execution.Session.ID()
	s.runMu.Lock()
	s.runIDs[id] = true
	s.runActive[id] = cancel
	s.runMu.Unlock()
	if err := s.host(execution.Session, execution.CloseResources, execution.ScopeOwner); err != nil {
		s.settleRun(id, nil)
		return err
	}
	return nil
}

func (s *Server) settleRun(id string, err error) {
	if err != nil {
		s.mu.Lock()
		s.runErr = errors.Join(s.runErr, fmt.Errorf("run %s: %w", id, err))
		s.mu.Unlock()
	}
	s.runMu.Lock()
	delete(s.runActive, id)
	s.runMu.Unlock()
}
