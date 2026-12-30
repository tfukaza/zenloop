// Package server hosts persistent coding sessions independently of HTTP clients.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/brokerclient"
	"github.com/tfukaza/zenloop/code/internal/agentdirectory"
	"github.com/tfukaza/zenloop/code/internal/runs"
	"github.com/tfukaza/zenloop/code/internal/sessionstate"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/work"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

type Config struct {
	// EnableModelRuns approves startup YAML grants and their target definitions.
	EnableModelRuns bool
	// ToolContainerImage selects offline tool placement for all hosted sessions.
	ToolContainerImage string
	// MCPConnectorManifest selects operator-approved MCP profiles for managed containers.
	MCPConnectorManifest string
	// MaxRequestBytes bounds encoded HTTP bodies; zero selects 4 MiB.
	MaxRequestBytes   int64
	WorkingDir, Token string
	// Broker joins a shared Code broker. Nil selects in-process messaging.
	Broker *brokerclient.Config
	// ResolveModel overrides how declared models are bound. Nil selects Code's resolver.
	ResolveModel code.ResolveModelCallback
	// OpenMCP connects the MCP bindings used by a coding session.
	OpenMCP func(context.Context, code.MCPConfig, string) (code.MCPCatalog, func() error, error)
}
type hosted struct {
	scopeOwner  string
	session     *sdk.Session
	cleanup     func() error
	cleanupOnce sync.Once
	cleanupErr  error
	closing     bool
}

// Server owns the project journal, loaded sessions, and notification subscriptions.
type Server struct {
	placement  *codeyaml.ToolContainer
	modelRuns  *runs.ModelRuns
	runMu      sync.Mutex
	runKeys    map[string]runClaim
	runIDs     map[string]bool
	runActive  map[string]context.CancelCauseFunc
	runErr     error
	ctx        context.Context
	cancel     context.CancelCauseFunc
	stopParent func() bool
	cfg        Config
	broker     messaging.Broker
	store      *sessionstate.Store
	restoring  map[string]bool
	mu         sync.Mutex
	sessions   map[string]*hosted
	clients    map[chan string]struct{}
	workers    sync.WaitGroup
	closing    bool
	closeOnce  sync.Once
	closeDone  chan struct{}
	closeErr   error
}

func New(ctx context.Context, cfg Config) (*Server, error) {
	if ctx == nil {
		return nil, fmt.Errorf("backend context required")
	}
	if cfg.MaxRequestBytes < 0 {
		return nil, fmt.Errorf("request body limit must be positive")
	}
	if cfg.MaxRequestBytes == 0 {
		cfg.MaxRequestBytes = 4 << 20
	}
	if cfg.Token == "" {
		return nil, fmt.Errorf("worker token required")
	}
	files, err := workspace.Open(cfg.WorkingDir)
	if err != nil {
		return nil, fmt.Errorf("project directory: %w", err)
	}
	cfg.WorkingDir, err = filepath.EvalSymlinks(files.WorkingDir())
	_ = files.Close()
	if err != nil {
		return nil, fmt.Errorf("canonical project directory: %w", err)
	}
	if cfg.ToolContainerImage != "" && cfg.Broker != nil {
		return nil, fmt.Errorf("offline tools require in-process messaging")
	}
	placement, err := codeyaml.ApproveToolContainer(ctx, cfg.WorkingDir, cfg.ToolContainerImage, cfg.MCPConnectorManifest)
	if err != nil {
		return nil, err
	}
	parent := ctx
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(parent))
	stop := context.AfterFunc(parent, func() { cancel(runs.ErrInterrupted) })
	defer func() {
		if ctx.Err() != nil {
			stop()
		}
	}()
	var broker messaging.Broker
	if cfg.Broker == nil {
		broker, err = agentdirectory.NewBroker(ctx)
	} else {
		broker, err = brokerclient.New(ctx, *cfg.Broker)
	}
	if err != nil {
		cancel(nil)
		return nil, fmt.Errorf("start project messaging: %w", err)
	}
	s := &Server{placement: placement, ctx: ctx, cancel: cancel, cfg: cfg, broker: broker, sessions: map[string]*hosted{}, clients: map[chan string]struct{}{}}
	s.stopParent = stop
	s.restoring = make(map[string]bool)
	s.runKeys = make(map[string]runClaim)
	s.runIDs = make(map[string]bool)
	s.runActive = make(map[string]context.CancelCauseFunc)
	s.closeDone = make(chan struct{})
	s.store, err = sessionstate.Open(cfg.WorkingDir)
	if err != nil {
		cancel(nil)
		_ = broker.Close(context.Background())
		return nil, err
	}
	if cfg.EnableModelRuns {
		s.modelRuns, err = runs.NewModelRuns(s.ctx, s.sessionConfig(), s.openOptions(), s.store, s.hostModelRun, s.settleRun, s.notify)
	}
	if err == nil {
		err = s.recoverRuns()
	}
	if err != nil {
		cancel(nil)
		return nil, errors.Join(err, s.store.Close(), broker.Close(context.Background()))
	}
	return s, nil
}
func (h *hosted) closeResources() error {
	h.cleanupOnce.Do(func() {
		if h.cleanup != nil {
			h.cleanupErr = h.cleanup()
		}
	})
	return h.cleanupErr
}

func (s *Server) Close(ctx context.Context) error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closing = true
		all := make([]*hosted, 0, len(s.sessions))
		for _, h := range s.sessions {
			all = append(all, h)
		}
		s.mu.Unlock()
		s.stopParent()
		s.cancel(runs.ErrInterrupted)
		go s.finishClose(all)
	})
	select {
	case <-s.closeDone:
		return s.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) finishClose(sessions []*hosted) {
	defer close(s.closeDone)
	for _, h := range sessions {
		s.closeErr = errors.Join(s.closeErr, h.session.Close(context.Background()), h.closeResources())
	}
	s.workers.Wait()
	if s.modelRuns != nil {
		s.modelRuns.Join()
	}
	s.closeErr = errors.Join(s.closeErr, s.runErr, s.broker.Close(context.Background()), s.store.Close())
}
func (s *Server) notify(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.clients {
		select {
		case ch <- id:
		default:
			close(ch)
			delete(s.clients, ch)
		}
	}
}
func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func failure(w http.ResponseWriter, status int, err error) {
	write(w, status, api.Error{Code: http.StatusText(status), Error: err.Error()})
}
func decode(w http.ResponseWriter, r *http.Request, v any) error { return decodeLimit(w, r, v, 4<<20) }
func decodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected one JSON value")
	}
	return nil
}
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+api.Prefix+"/sessions", s.list)
	mux.HandleFunc("POST "+api.Prefix+"/sessions", s.create)
	mux.HandleFunc("GET "+api.Prefix+"/sessions/{session}", s.inspect)
	mux.HandleFunc("POST "+api.Prefix+"/sessions/{session}/close", s.closeSession)
	mux.HandleFunc("POST "+api.Prefix+"/sessions/{session}/restore", s.restore)
	mux.HandleFunc("GET "+api.Prefix+"/sessions/{session}/agents/{agent}", s.inspectAgent)
	mux.HandleFunc("POST "+api.Prefix+"/sessions/{session}/agents/{agent}/messages", s.message)
	mux.HandleFunc("POST "+api.Prefix+"/sessions/{session}/agents/{agent}/start", s.start)
	mux.HandleFunc("POST "+api.Prefix+"/sessions/{session}/agents/{agent}/fork", s.forkAgent)
	mux.HandleFunc("GET "+api.Prefix+"/sessions/{session}/operations/{operation}", s.receipt)
	mux.HandleFunc("POST "+api.Prefix+"/sessions/{session}/tasks/{task}/cancel", s.cancelTask)
	mux.HandleFunc("GET "+api.Prefix+"/sessions/{session}/work/{work}", s.inspectWork)
	mux.HandleFunc("POST "+api.Prefix+"/sessions/{session}/work/{work}/cancel", s.cancelWork)
	mux.HandleFunc("GET "+api.Prefix+"/agents", s.listAgents)
	mux.HandleFunc("GET "+api.Prefix+"/definitions", s.listDefinitions)
	mux.HandleFunc("POST "+api.Prefix+"/runs", s.submitRun)
	mux.HandleFunc("GET "+api.Prefix+"/runs", s.listRuns)
	mux.HandleFunc("GET "+api.Prefix+"/runs/{run}", s.inspectRun)
	mux.HandleFunc("POST "+api.Prefix+"/runs/{run}/cancel", s.cancelRun)
	mux.HandleFunc("GET "+api.Prefix+"/events", s.events)
	s.registerSettings(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		if s.closing {
			s.mu.Unlock()
			failure(w, 503, fmt.Errorf("server closing"))
			return
		}
		s.workers.Add(1)
		s.mu.Unlock()
		defer s.workers.Done()
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.cfg.Token)) != 1 {
			failure(w, 401, fmt.Errorf("unauthorized"))
			return
		}
		mux.ServeHTTP(w, r)
	})
}
func (s *Server) get(w http.ResponseWriter, r *http.Request) *hosted {
	s.mu.Lock()
	h := s.sessions[r.PathValue("session")]
	s.mu.Unlock()
	if h == nil {
		failure(w, 404, fmt.Errorf("unknown session"))
	}
	return h
}
func (s *Server) writableSession(w http.ResponseWriter, r *http.Request) *hosted {
	id := r.PathValue("session")
	s.runMu.Lock()
	active := s.runActive[id] != nil
	s.runMu.Unlock()
	if active {
		failure(w, 409, fmt.Errorf("session is owned by an active run"))
		return nil
	}
	return s.get(w, r)
}

func (s *Server) list(w http.ResponseWriter, _ *http.Request) {
	ids, err := s.store.IDs()
	if err != nil {
		failure(w, 500, err)
		return
	}
	result := make([]api.Session, 0, len(ids))
	for _, id := range ids {
		v, loaded, err := s.committed(id)
		if err != nil {
			failure(w, 500, err)
			return
		}
		result = append(result, s.savedDTO(v, loaded))
	}
	write(w, 200, result)
}
func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	if err := decode(w, r, &struct{}{}); err != nil {
		failure(w, 400, err)
		return
	}
	session, cleanup, err := s.openSession(nil)
	if err != nil {
		failure(w, 400, err)
		return
	}
	v, err := s.store.Get(session.ID())
	if err != nil {
		err = errors.Join(err, session.Close(context.Background()))
		if cleanup != nil {
			err = errors.Join(err, cleanup())
		}
		failure(w, 500, err)
		return
	}
	if err := s.host(session, cleanup, ""); err != nil {
		failure(w, 409, err)
		return
	}
	write(w, 201, s.savedDTO(v, true))
}

func (s *Server) host(session *sdk.Session, cleanup func() error, scopeOwner string) error {
	h := &hosted{session: session, cleanup: cleanup, scopeOwner: scopeOwner}

	sub, err := session.Observe(s.ctx)
	if err != nil {
		return errors.Join(err, session.Close(context.Background()), h.closeResources())
	}
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		sub.Close()
		return errors.Join(fmt.Errorf("server closing"), session.Close(context.Background()), h.closeResources())
	}
	s.sessions[session.ID()] = h
	s.workers.Add(1)
	if s.placement != nil {
		s.workers.Add(1)
	}
	s.mu.Unlock()
	go func() {
		defer s.workers.Done()
		defer sub.Close()
		for range sub.Changed {
			s.notify(session.ID())
		}
	}()
	if s.placement != nil {
		go s.watchOfflineSession(h)
	}
	s.notify(session.ID())
	return nil
}

func (s *Server) watchOfflineSession(h *hosted) {
	defer s.workers.Done()
	select {
	case <-s.ctx.Done():
		return
	case <-h.session.Done():
	}
	id := h.session.ID()
	s.mu.Lock()
	if s.closing || h.closing || s.sessions[id] != h {
		s.mu.Unlock()
		return
	}
	h.closing = true
	s.mu.Unlock()
	if err := s.closeHosted(h); err != nil {
		s.mu.Lock()
		s.runErr = errors.Join(s.runErr, err)
		s.mu.Unlock()
	}
}

func (s *Server) inspect(w http.ResponseWriter, r *http.Request) {
	if v, loaded, ok := s.readCommitted(w, r); ok {
		write(w, 200, s.savedDTO(v, loaded))
	}
}
func (s *Server) closeSession(w http.ResponseWriter, r *http.Request) {
	h := s.writableSession(w, r)
	if h == nil {
		return
	}
	s.mu.Lock()
	if h.closing {
		s.mu.Unlock()
		failure(w, 409, fmt.Errorf("session closing"))
		return
	}
	h.closing = true
	s.mu.Unlock()
	if err := s.closeHosted(h); err != nil {
		failure(w, 500, err)
		return
	}
	write(w, 200, map[string]bool{"closed": true})
}

func (s *Server) closeHosted(h *hosted) error {
	id := h.session.ID()
	h.session.Cancel()
	var runErr error
	if s.modelRuns != nil {
		runErr = s.modelRuns.JoinCaller(h.session)
	}
	err := errors.Join(runErr, s.closeBorrowed(id), h.session.Close(context.Background()), h.closeResources())
	s.mu.Lock()
	delete(s.sessions, id)
	s.mu.Unlock()
	s.notify(id)
	return err
}

func (s *Server) closeBorrowed(owner string) error {
	s.mu.Lock()
	var children []*hosted
	for id, h := range s.sessions {
		if h.scopeOwner == owner {
			children = append(children, h)
			delete(s.sessions, id)
		}
	}
	s.mu.Unlock()
	var err error
	for _, h := range children {
		err = errors.Join(err, h.session.Close(context.Background()), h.closeResources())
		s.notify(h.session.ID())
	}
	return err
}

func (s *Server) input(w http.ResponseWriter, r *http.Request) (*hosted, *sdk.Session, api.MessageInput, bool) {
	h := s.writableSession(w, r)
	if h == nil {
		return nil, nil, api.MessageInput{}, false
	}
	a, ok := h.session.Agent(r.PathValue("agent"))
	if !ok {
		failure(w, 404, fmt.Errorf("unknown agent"))
		return nil, nil, api.MessageInput{}, false
	}
	var in api.MessageInput
	if err := decodeLimit(w, r, &in, s.cfg.MaxRequestBytes); err != nil {
		failure(w, 400, err)
		return nil, nil, in, false
	}
	if in.Content != nil && in.Text != "" {
		failure(w, 400, fmt.Errorf("text and content are mutually exclusive"))
		return nil, nil, in, false
	}
	if in.Urgency != "" && in.Urgency != "normal" && in.Urgency != "urgent" {
		failure(w, 400, fmt.Errorf("invalid urgency"))
		return nil, nil, in, false
	}
	return h, a, in, true
}
func (s *Server) message(w http.ResponseWriter, r *http.Request) {
	h, a, in, ok := s.input(w, r)
	if !ok {
		return
	}
	urgency := messaging.Normal
	if in.Urgency == "urgent" {
		urgency = messaging.Urgent
	}
	operation := sdk.Operation{Input: &sdk.UserMessage{Text: in.Text}, Urgency: urgency, Checkpoint: true}
	if in.Content != nil {
		operation.Input = &sdk.UserMessage{Content: in.Content}
	}
	op, err := a.Submit(r.Context(), operation)
	if err != nil {
		status := 409
		if errors.Is(err, messaging.ErrFull) || errors.Is(err, sdk.ErrWorkCapacity) {
			status = 429
		}
		failure(w, status, err)
		return
	}
	s.notify(h.session.ID())
	write(w, 202, api.Receipt{OperationID: string(op.ID()), Status: string(sdk.OperationPending)})
}
func (s *Server) start(w http.ResponseWriter, r *http.Request) {
	h, a, in, ok := s.input(w, r)
	if !ok {
		return
	}
	task, err := a.StartInputTask(sdk.UserMessage{Text: in.Text, Content: in.Content})
	if err != nil {
		failure(w, 409, err)
		return
	}
	s.notify(h.session.ID())
	write(w, 202, api.Started{TaskID: task.ID()})
}
func (s *Server) forkAgent(w http.ResponseWriter, r *http.Request) {
	if err := decode(w, r, &struct{}{}); err != nil {
		failure(w, 400, err)
		return
	}
	h := s.writableSession(w, r)
	if h == nil {
		return
	}
	parent, ok := h.session.Agent(r.PathValue("agent"))
	if !ok {
		failure(w, 404, fmt.Errorf("unknown agent"))
		return
	}
	child, err := parent.Fork()
	if err != nil {
		failure(w, 409, err)
		return
	}
	snapshot := child.Snapshot()
	s.notify(h.session.ID())
	write(w, 201, api.Agent{ID: snapshot.ID, Name: snapshot.Name, ParentID: snapshot.ParentID, Status: string(snapshot.Status), Residency: "loaded", Model: snapshot.Parameters.Model.ModelID()})
}

func (s *Server) cancelWork(w http.ResponseWriter, r *http.Request) {
	if err := decode(w, r, &struct{}{}); err != nil {
		failure(w, 400, err)
		return
	}
	h := s.writableSession(w, r)
	if h == nil {
		return
	}
	item, ok := h.session.Work(r.PathValue("work"))
	if !ok {
		failure(w, 404, fmt.Errorf("unknown background work"))
		return
	}
	item.Cancel()
	write(w, 202, map[string]bool{"accepted": true})
}

func (s *Server) receipt(w http.ResponseWriter, r *http.Request) {
	if v, _, ok := s.readCommitted(w, r); ok {
		op, found := v.Operations[sdk.OperationID(r.PathValue("operation"))]
		if !found {
			failure(w, 404, fmt.Errorf("unknown operation"))
			return
		}
		write(w, 200, savedReceipt(op))
	}
}
func (s *Server) cancelTask(w http.ResponseWriter, r *http.Request) {
	h := s.writableSession(w, r)
	if h == nil {
		return
	}
	for _, t := range h.session.Tasks() {
		if t.ID() == r.PathValue("task") {
			t.Cancel()
			write(w, 202, map[string]bool{"accepted": true})
			return
		}
	}
	failure(w, 404, fmt.Errorf("unknown task"))
}
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	ch := make(chan string, 64)
	s.mu.Lock()
	s.clients[ch] = struct{}{}
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.clients, ch); s.mu.Unlock() }()
	w.Header().Set("Content-Type", "text/event-stream")
	rc := http.NewResponseController(w)
	send := func(kind string, data any) error {
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		b, _ := json.Marshal(data)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, b); err != nil {
			return err
		}
		return rc.Flush()
	}
	if send("ready", struct{}{}) != nil {
		return
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case id, ok := <-ch:
			if !ok {
				return
			}
			if send("changed", api.Changed{SessionID: id}) != nil {
				return
			}
		case <-ticker.C:
			_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}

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
		out.Tasks = append(out.Tasks, api.Task{ID: task.Info.ID, AgentID: task.Info.AgentID, Status: string(task.Info.Status)})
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
		OperationID: string(op.ID), Status: string(op.Status), TaskID: op.TaskID, Error: op.Error,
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
			runtime := message.Runtime
			out.Messages = append(out.Messages, api.ContextMessage{
				ID: string(message.ID), Kind: message.Kind, Message: value,
				Runtime: api.RuntimeContextRecord{
					Key: runtime.Key, Revision: runtime.Revision, Removed: runtime.Removed,
					TaskID: runtime.TaskID, ModelCall: runtime.ModelCall,
				},
			})
		}
		for _, operationID := range v.OperationOrder {
			op := v.Operations[operationID]
			if op.AgentID != id {
				continue
			}
			in := savedReceipt(op).Input
			message := api.QueuedMessage{ID: string(op.ID), Text: in.Text, Content: in.Content, Urgency: in.Urgency}
			switch op.Status {
			case sdk.OperationPending:
				out.QueuedMessages = append(out.QueuedMessages, message)
			case sessionstate.OperationInterrupted:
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
			out.Status, out.Error = string(task.Info.Status), task.Error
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
