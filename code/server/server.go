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
	"path/filepath"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/code/api"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	messagingtools "github.com/tfukaza/zenloop/sdk/messaging/tools"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

type Config struct {
	// MaxRequestBytes bounds encoded HTTP bodies; zero selects 4 MiB.
	MaxRequestBytes   int64
	WorkingDir, Token string
	// NewSession constructs a hosted session using the server-owned broker.
	NewSession func(context.Context, messaging.Broker) (*sdk.Session, error)
}
type hosted struct {
	session  *sdk.Session
	receipts map[string]api.Receipt
	terminal []string
}

// Server owns sessions, receipt waiters, and notification subscriptions.
type Server struct {
	ctx      context.Context
	cancel   context.CancelFunc
	cfg      Config
	broker   messaging.Broker
	mu       sync.Mutex
	sessions map[string]*hosted
	clients  map[chan string]struct{}
	workers  sync.WaitGroup
	closing  bool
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
	ctx, cancel := context.WithCancel(ctx)
	broker, err := embedded.New(ctx, messaging.Config{Limits: messaging.Limits{
		MaxAgents: 256, MaxChannels: 64, MaxPendingMessages: 4096, MaxPendingBytes: 16 << 20,
		MaxInboxMessages: 256, MaxInboxBytes: 4 << 20, MaxMessageBytes: 256 << 10,
	}})
	if err != nil {
		cancel()
		return nil, err
	}
	s := &Server{ctx: ctx, cancel: cancel, cfg: cfg, broker: broker, sessions: map[string]*hosted{}, clients: map[chan string]struct{}{}}
	if cfg.NewSession == nil {
		s.cfg.NewSession = func(ctx context.Context, broker messaging.Broker) (*sdk.Session, error) {
			return codeyaml.NewSession(ctx, codeyaml.SessionConfig{
				WorkingDir: cfg.WorkingDir, Messaging: broker,
				Tools: []tool.Tool{listAgentsTool{s}, messagingtools.Publish{}, messagingtools.Subscribe{}, messagingtools.Unsubscribe{}, messagingtools.ListQueues{}, messagingtools.PeekMessages{}, messagingtools.DeleteQueue{}},
			})
		}
	}
	return s, nil
}
func (s *Server) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closing = true
	all := make([]*sdk.Session, 0, len(s.sessions))
	for _, h := range s.sessions {
		all = append(all, h.session)
	}
	s.mu.Unlock()
	s.cancel()
	var result error
	for _, session := range all {
		result = errors.Join(result, session.Close(ctx))
	}
	done := make(chan struct{})
	go func() { s.workers.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		result = errors.Join(result, ctx.Err())
	}
	return errors.Join(result, s.broker.Close(ctx))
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
func agentDTO(a *sdk.Session) api.Agent {
	v := a.Snapshot()
	model := ""
	if v.Parameters.Model != nil {
		model = v.Parameters.Model.ModelID()
	}
	return api.Agent{ID: v.ID, Name: v.Name, ParentID: v.ParentID, Status: string(v.Status), ActiveTaskID: v.ActiveTaskID, Model: model}
}
func sessionDTO(s *sdk.Session) api.Session {
	out := api.Session{ID: s.ID(), RootAgentID: s.ID(), Closed: s.Closed(), Agents: []api.Agent{}, Tasks: []api.Task{}, Background: []api.Work{}}
	for _, v := range s.Agents() {
		if a, ok := s.Agent(v.ID); ok {
			out.Agents = append(out.Agents, agentDTO(a))
		}
	}
	for _, t := range s.Tasks() {
		out.Tasks = append(out.Tasks, api.Task{ID: t.ID(), AgentID: t.AgentID(), Status: string(t.Status())})
	}
	for _, v := range s.Background() {
		out.Background = append(out.Background, api.Work{ID: v.ID, Name: v.Name, Kind: string(v.Kind), AgentID: v.AgentID, InvokedByAgentID: v.InvokedByAgentID, Status: string(v.Status)})
	}
	return out
}
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/sessions", s.list)
	mux.HandleFunc("POST /api/v1/sessions", s.create)
	mux.HandleFunc("GET /api/v1/sessions/{session}", s.inspect)
	mux.HandleFunc("POST /api/v1/sessions/{session}/close", s.closeSession)
	mux.HandleFunc("GET /api/v1/sessions/{session}/agents/{agent}", s.agent)
	mux.HandleFunc("POST /api/v1/sessions/{session}/agents/{agent}/messages", s.message)
	mux.HandleFunc("POST /api/v1/sessions/{session}/agents/{agent}/start", s.start)
	mux.HandleFunc("GET /api/v1/sessions/{session}/operations/{operation}", s.receipt)
	mux.HandleFunc("POST /api/v1/sessions/{session}/tasks/{task}/cancel", s.cancelTask)
	mux.HandleFunc("GET /api/v1/sessions/{session}/work/{work}", s.work)
	mux.HandleFunc("GET /api/v1/agents", s.listAgents)
	mux.HandleFunc("GET /api/v1/events", s.events)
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
func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	all := make([]*sdk.Session, 0, len(s.sessions))
	for _, h := range s.sessions {
		all = append(all, h.session)
	}
	s.mu.Unlock()
	out := []api.Session{}
	for _, v := range all {
		out = append(out, sessionDTO(v))
	}
	write(w, 200, out)
}
func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if err := decode(w, r, &body); err != nil {
		failure(w, 400, err)
		return
	}
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		failure(w, 409, fmt.Errorf("server closing"))
		return
	}
	s.workers.Add(1)
	s.mu.Unlock()
	defer s.workers.Done()
	session, err := s.cfg.NewSession(s.ctx, s.broker)
	if err != nil {
		failure(w, 400, err)
		return
	}
	sub, err := session.Observe(s.ctx)
	if err != nil {
		session.Close(s.ctx)
		failure(w, 409, err)
		return
	}
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		sub.Close()
		session.Close(context.Background())
		failure(w, 409, fmt.Errorf("server closing"))
		return
	}
	s.sessions[session.ID()] = &hosted{session: session, receipts: map[string]api.Receipt{}}
	s.workers.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.workers.Done()
		defer sub.Close()
		for range sub.Changed {
			s.notify(session.ID())
		}
	}()
	s.notify(session.ID())
	write(w, 201, sessionDTO(session))
}
func (s *Server) inspect(w http.ResponseWriter, r *http.Request) {
	if h := s.get(w, r); h != nil {
		write(w, 200, sessionDTO(h.session))
	}
}
func (s *Server) closeSession(w http.ResponseWriter, r *http.Request) {
	h := s.get(w, r)
	if h == nil {
		return
	}
	h.session.Cancel()
	s.mu.Lock()
	s.workers.Add(1)
	s.mu.Unlock()
	go func() { defer s.workers.Done(); _ = h.session.Close(s.ctx); s.notify(h.session.ID()) }()
	write(w, 202, map[string]bool{"accepted": true})
}
func (s *Server) agent(w http.ResponseWriter, r *http.Request) {
	h := s.get(w, r)
	if h == nil {
		return
	}
	a, ok := h.session.Agent(r.PathValue("agent"))
	if !ok {
		failure(w, 404, fmt.Errorf("unknown agent"))
		return
	}
	out := api.AgentDetail{Agent: agentDTO(a), Messages: []api.ContextMessage{}, QueuedMessages: []api.QueuedMessage{}}
	for _, v := range a.ContextWindow().All() {
		data, _ := json.Marshal(v.Message)
		out.Messages = append(out.Messages, api.ContextMessage{ID: string(v.ID), Kind: v.Kind, Message: data})
	}
	for _, v := range a.QueuedMessages() {
		urgency := "normal"
		if v.Urgency == messaging.Urgent {
			urgency = "urgent"
		}
		out.QueuedMessages = append(out.QueuedMessages, api.QueuedMessage{ID: string(v.ID), Text: v.Text, Content: v.Content, Urgency: urgency})
	}
	write(w, 200, out)
}
func (s *Server) input(w http.ResponseWriter, r *http.Request) (*hosted, *sdk.Session, api.MessageInput, bool) {
	h := s.get(w, r)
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
	operation := sdk.Operation{Message: &in.Text, Urgency: urgency}
	if in.Content != nil {
		operation.Message = nil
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
	id := string(op.ID())
	receipt := api.Receipt{OperationID: id, Status: "pending"}
	s.mu.Lock()
	h.receipts[id] = receipt
	s.workers.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.workers.Done()
		task, err := op.Wait(s.ctx)
		s.mu.Lock()
		result := receipt
		result.Status = "applied"
		if task != nil {
			result.TaskID = task.ID()
		}
		if err != nil {
			result.Status = "rejected"
			result.Error = err.Error()
		}
		h.receipts[id] = result
		h.terminal = append(h.terminal, id)
		if len(h.terminal) > 256 {
			delete(h.receipts, h.terminal[0])
			h.terminal = h.terminal[1:]
		}
		s.mu.Unlock()
		s.notify(h.session.ID())
	}()
	write(w, 202, receipt)
}
func (s *Server) start(w http.ResponseWriter, r *http.Request) {
	_, a, in, ok := s.input(w, r)
	if !ok {
		return
	}
	priorTasks := make(map[string]bool)
	for _, task := range a.Tasks() {
		priorTasks[task.ID()] = true
	}
	var err error
	if in.Content != nil {
		err = a.StartInput(sdk.UserMessage{Content: in.Content})
	} else {
		err = a.Start(in.Text)
	}
	if err != nil {
		status := 409
		if errors.Is(err, messaging.ErrFull) || errors.Is(err, sdk.ErrWorkCapacity) {
			status = 429
		}
		failure(w, status, err)
		return
	}
	for _, task := range a.Tasks() {
		if task.AgentID() == a.ID() && !priorTasks[task.ID()] {
			write(w, 202, api.Started{TaskID: task.ID()})
			return
		}
	}
	failure(w, 500, fmt.Errorf("started task was not retained"))
}
func (s *Server) receipt(w http.ResponseWriter, r *http.Request) {
	h := s.get(w, r)
	if h == nil {
		return
	}
	s.mu.Lock()
	v, ok := h.receipts[r.PathValue("operation")]
	s.mu.Unlock()
	if !ok {
		failure(w, 404, fmt.Errorf("unknown or expired operation"))
		return
	}
	write(w, 200, v)
}
func (s *Server) cancelTask(w http.ResponseWriter, r *http.Request) {
	h := s.get(w, r)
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
func (s *Server) work(w http.ResponseWriter, r *http.Request) {
	h := s.get(w, r)
	if h == nil {
		return
	}
	v, ok := h.session.Work(r.PathValue("work"))
	if !ok {
		failure(w, 404, fmt.Errorf("unknown work"))
		return
	}
	info := v.Snapshot()
	out := api.Work{ID: info.ID, Kind: string(info.Kind), Name: info.Name, AgentID: info.AgentID, InvokedByAgentID: info.InvokedByAgentID, Status: string(info.Status)}
	select {
	case <-v.Done():
		switch v := v.(type) {
		case *sdk.ToolRun:
			var err error
			value, waitErr := v.Wait(r.Context())
			err = waitErr
			out.Output, _ = json.Marshal(value)
			if err != nil {
				out.Error = err.Error()
			}
		case *sdk.Task:
			result, err := v.Wait(r.Context())
			out.Output, _ = json.Marshal(result)
			if err != nil {
				out.Error = err.Error()
			}
		}
	default:
	}
	write(w, 200, out)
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
			if send("ping", struct{}{}) != nil {
				return
			}
		}
	}
}
