package toolworker

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/toolworker/internal/wire"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/wordid"
	"github.com/tfukaza/zenloop/sdk/workspace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// Server serves one active worker session at a time. It must not be copied.
// Workspace files survive session closure. Sessions are not tenant boundaries.
type Server struct {
	config   ServerConfig
	limits   Limits
	registry *tool.Registry
	allowed  map[string]bool
	grpc     *grpc.Server
	mu       sync.Mutex
	session  *workerSession
	stopped  bool
}
type rpcServer struct {
	wire.UnimplementedToolWorkerServer
	server *Server
}

type workerSession struct {
	maxPayloadBytes int
	id, owner       string
	ctx             context.Context
	cancel          context.CancelFunc
	files           *workspace.FS
	grants          map[string]bool
	executions      map[string]string
	active          int
	ids             wordid.Allocator
	wg              sync.WaitGroup
	closing         bool
	done            chan struct{}
}

// NewServer validates and snapshots definitions without opening a listener.
func NewServer(c ServerConfig) (*Server, error) {
	c.NestedTools = slices.Clone(c.NestedTools)
	c.ScopedTools = slices.Clone(c.ScopedTools)
	if c.TLS == nil || len(c.TLS.Certificates) == 0 || c.TLS.ClientCAs == nil {
		return nil, fmt.Errorf("worker mutual TLS certificate and client CA required")
	}
	limits, err := c.Limits.resolve()
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]bool, len(c.AllowedClients))
	for _, id := range c.AllowedClients {
		u, e := url.Parse(id)
		if e != nil || u.Scheme == "" || u.Host == "" {
			return nil, fmt.Errorf("invalid allowed client URI")
		}
		allowed[id] = true
	}
	if len(allowed) == 0 {
		return nil, fmt.Errorf("allowed client identities required")
	}
	if c.Workspace == "" {
		return nil, fmt.Errorf("worker workspace required")
	}
	fs, err := workspace.Open(c.Workspace)
	if err != nil {
		return nil, err
	}
	c.Workspace = fs.WorkingDir()
	_ = fs.Close()
	bases := make([]tool.Tool, len(c.Tools))
	for i, t := range c.Tools {
		if t == nil {
			return nil, fmt.Errorf("nil tool")
		}
		bases[i] = tool.BusinessTool(t)
	}
	registry, err := tool.NewRegistry(bases)
	if err != nil {
		return nil, err
	}
	s := &Server{config: c, limits: limits, registry: registry, allowed: allowed}
	tc := c.TLS.Clone()
	tc.ClientAuth = tls.RequireAndVerifyClientCert
	if tc.MinVersion < tls.VersionTLS13 {
		tc.MinVersion = tls.VersionTLS13
	}
	s.grpc = grpc.NewServer(grpc.Creds(credentials.NewTLS(tc)), grpc.MaxRecvMsgSize(frameLimit(limits.MaxPayloadBytes)), grpc.MaxSendMsgSize(frameLimit(limits.MaxPayloadBytes)), grpc.WaitForHandlers(true), grpc.UnaryInterceptor(s.authorizeUnary), grpc.StreamInterceptor(s.authorizeStream))
	wire.RegisterToolWorkerServer(s.grpc, &rpcServer{server: s})
	h := health.NewServer()
	h.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(s.grpc, h)
	return s, nil
}

// Serve owns the listener until shutdown. Canceling ctx cancels active tools and
// joins handlers, which must cooperate with cancellation, before returning.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	defer l.Close()
	stopWatcher := make(chan struct{})
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		select {
		case <-ctx.Done():
		case <-stopWatcher:
		}
		s.mu.Lock()
		s.stopped = true
		var sessionDone <-chan struct{}
		if s.session != nil {
			s.beginCloseLocked(s.session)
			sessionDone = s.session.done
		}
		s.mu.Unlock()
		s.grpc.Stop()
		if sessionDone != nil {
			<-sessionDone
		}
	}()
	err := s.grpc.Serve(l)
	close(stopWatcher)
	<-shutdownDone
	if ctx.Err() != nil || err == grpc.ErrServerStopped {
		return nil
	}
	return err
}
func (s *Server) identity(ctx context.Context) (string, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return "", status.Error(codes.Unauthenticated, "TLS peer required")
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.VerifiedChains) == 0 {
		return "", status.Error(codes.Unauthenticated, "verified client required")
	}
	for _, u := range info.State.PeerCertificates[0].URIs {
		if s.allowed[u.String()] {
			return u.String(), nil
		}
	}
	return "", status.Error(codes.PermissionDenied, "client identity not allowed")
}
func (s *Server) authorizeUnary(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
	if _, err := s.identity(ctx); err != nil {
		return nil, err
	}
	return next(ctx, req)
}
func (s *Server) authorizeStream(srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler) error {
	if _, err := s.identity(stream.Context()); err != nil {
		return err
	}
	return next(srv, stream)
}
func (rpc *rpcServer) OpenSession(ctx context.Context, r *wire.OpenSessionRequest) (*wire.OpenSessionResponse, error) {
	s := rpc.server
	owner, err := s.identity(ctx)
	if err != nil {
		return nil, err
	}
	if r.Protocol != protocolVersion {
		return nil, status.Error(codes.FailedPrecondition, "unsupported worker protocol")
	}
	if len(r.Tools) == 0 {
		return nil, status.Error(codes.InvalidArgument, "at least one tool required")
	}
	requested := maxPayloadBytes
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if v := md.Get(maxPayloadHeader); len(v) > 0 {
			var e error
			requested, e = strconv.Atoi(v[0])
			if e != nil {
				return nil, status.Error(codes.InvalidArgument, "invalid payload limit")
			}
		}
	}
	requested, err = payloadLimit(requested)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	limit := min(requested, s.limits.MaxPayloadBytes)
	if err := grpc.SetHeader(ctx, metadata.Pairs(maxPayloadHeader, strconv.Itoa(limit))); err != nil {
		return nil, err
	}
	grants := make(map[string]bool, len(r.Tools))
	for _, contract := range r.Tools {
		t, ok := s.registry.Lookup(contract.Name)
		if !ok {
			return nil, status.Error(codes.FailedPrecondition, "requested tool unavailable")
		}
		hash, e := fingerprint(t)
		if e != nil {
			return nil, status.Error(codes.Internal, "cannot fingerprint tool")
		}
		if grants[contract.Name] || !bytes.Equal(hash, contract.Fingerprint) {
			return nil, status.Error(codes.FailedPrecondition, "tool contract mismatch")
		}
		grants[contract.Name] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil, status.Error(codes.Unavailable, "worker stopped")
	}
	if s.session != nil {
		return nil, status.Error(codes.ResourceExhausted, "worker already has an active session")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	fs, e := workspace.Open(s.config.Workspace)
	if e != nil {
		return nil, status.Error(codes.Internal, "workspace unavailable")
	}
	sessionCtx, cancel := context.WithCancel(context.Background())
	session := &workerSession{maxPayloadBytes: limit, id: rand.Text(), owner: owner, ctx: sessionCtx, cancel: cancel, files: fs, grants: grants, executions: make(map[string]string), done: make(chan struct{}), ids: wordid.Local()}
	s.session = session
	return &wire.OpenSessionResponse{SessionId: session.id}, nil
}
func (s *Server) sessionLocked(id, owner string) (*workerSession, error) {
	session := s.session
	if session == nil || session.id != id {
		return nil, status.Error(codes.NotFound, "worker session lost or closed")
	}
	if session.owner != owner {
		return nil, status.Error(codes.PermissionDenied, "session owned by another identity")
	}
	return session, nil
}
func (rpc *rpcServer) Execute(ctx context.Context, r *wire.ExecuteRequest) (*wire.ExecuteResponse, error) {
	s := rpc.server
	owner, err := s.identity(ctx)
	if err != nil {
		return nil, err
	}
	if len(r.ExecutionId) == 0 || len(r.ExecutionId) > 128 {
		return nil, status.Error(codes.InvalidArgument, "execution ID required, at most 128 bytes")
	}
	if len(r.Arguments) > s.limits.MaxPayloadBytes {
		return nil, status.Error(codes.ResourceExhausted, "arguments exceed payload limit")
	}
	call := model.NewToolCall(model.ToolCallInput{Name: r.Tool, Arguments: r.Arguments})
	if err := s.registry.ValidateCall(call); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid tool arguments")
	}
	s.mu.Lock()
	session, err := s.sessionLocked(r.SessionId, owner)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if len(r.Arguments) > session.maxPayloadBytes {
		s.mu.Unlock()
		return nil, status.Error(codes.ResourceExhausted, "arguments exceed payload limit")
	}
	if session.closing {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "session closing")
	}
	if !session.grants[r.Tool] {
		s.mu.Unlock()
		return nil, status.Error(codes.PermissionDenied, "tool not granted")
	}
	if _, exists := session.executions[r.ExecutionId]; exists {
		s.mu.Unlock()
		return nil, status.Error(codes.AlreadyExists, "execution ID already accepted")
	}
	if session.active >= s.limits.MaxConcurrentExecutions || len(session.executions) >= s.limits.MaxExecutions {
		s.mu.Unlock()
		return nil, status.Error(codes.ResourceExhausted, "execution limit reached")
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return nil, status.FromContextError(err).Err()
	}
	session.executions[r.ExecutionId] = ExecutionRunning
	session.active++
	session.wg.Add(1)
	s.mu.Unlock()
	state := ExecutionFailed
	defer func() {
		s.mu.Lock()
		session.executions[r.ExecutionId] = state
		session.active--
		s.mu.Unlock()
		session.wg.Done()
	}()
	executionCtx, cancel := context.WithTimeout(ctx, s.limits.ExecutionTimeout)
	defer cancel()
	stop := context.AfterFunc(session.ctx, cancel)
	defer stop()
	callID, idErr := session.ids.Next(executionCtx, r.Tool)
	if idErr != nil {
		if executionCtx.Err() != nil {
			state = ExecutionCanceled
			return nil, status.FromContextError(executionCtx.Err()).Err()
		}
		return nil, status.Error(codes.Internal, "worker invocation ID allocation failed")
	}
	if values := metadata.ValueFromIncomingContext(executionCtx, "traceparent"); len(values) == 1 {
		executionCtx = tracing.ExtractTraceparent(executionCtx, values[0])
	}
	executionCtx, span := s.config.Tracing.StartSpan(executionCtx, tracing.Operation{Name: r.Tool, Kind: tracing.KindWorkerExecution, Attributes: map[string]string{"execution_id": r.ExecutionId, "tool": r.Tool}})
	defer func() {
		outcome := tracing.OutcomeError
		if state == ExecutionSucceeded {
			outcome = tracing.OutcomeSuccess
		} else if errors.Is(executionCtx.Err(), context.DeadlineExceeded) {
			outcome = tracing.OutcomeTimeout
		} else if state == ExecutionCanceled {
			outcome = tracing.OutcomeCanceled
		}
		span.End(tracing.Result{Outcome: outcome})
	}()
	invocation := tool.Context{Context: executionCtx, CallID: callID, Files: session.files, IDs: session.ids}
	if s.config.NestedTools != nil {
		grants := metadata.ValueFromIncomingContext(executionCtx, nestedToolHeader)
		invocation.AllowTool = func(name string) bool {
			return session.grants[name] && slices.Contains(s.config.NestedTools, name) && slices.Contains(grants, name)
		}
	}
	if slices.Contains(s.config.ScopedTools, r.Tool) {
		var err error
		invocation, err = bindFileScope(invocation, metadata.ValueFromIncomingContext(executionCtx, fileScopeHeader), s.config.PrepareFileScope)
		if err != nil {
			return nil, status.Error(codes.PermissionDenied, "invalid worker filesystem scope")
		}
	}
	data, toolErr := s.registry.Invoke(invocation, call)
	if executionCtx.Err() != nil {
		state = ExecutionCanceled
		return nil, status.FromContextError(executionCtx.Err()).Err()
	}
	encoded, encodeErr := json.Marshal(data)
	if encodeErr != nil {
		return nil, status.Error(codes.Internal, "cannot encode result")
	}
	contentBytes := 0
	if data.Content != nil {
		encodedContent, _ := json.Marshal(data.Content)
		contentBytes = len(encodedContent)
	}
	if len(data.Data)+contentBytes > session.maxPayloadBytes || len(encoded) > session.maxPayloadBytes+64 {
		return nil, status.Error(codes.ResourceExhausted, "tool result exceeds payload limit")
	}
	response := &wire.ExecuteResponse{Data: encoded}
	if toolErr != nil {
		message := toolErr.Error()
		bounded := strings.ToValidUTF8(message[:min(len(message), 4096)], "?")
		response.ToolError = &bounded
	} else {
		state = ExecutionSucceeded
	}
	return response, nil
}
func (rpc *rpcServer) GetExecution(ctx context.Context, r *wire.GetExecutionRequest) (*wire.GetExecutionResponse, error) {
	s := rpc.server
	owner, err := s.identity(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session, err := s.sessionLocked(r.SessionId, owner)
	if err != nil {
		return nil, err
	}
	state, ok := session.executions[r.ExecutionId]
	if !ok {
		return nil, status.Error(codes.NotFound, "execution state unknown")
	}
	return &wire.GetExecutionResponse{State: state}, nil
}
func (s *Server) beginCloseLocked(session *workerSession) {
	if session.closing {
		return
	}
	session.closing = true
	session.cancel()
	go func() {
		session.wg.Wait()
		_ = session.files.Close()
		s.mu.Lock()
		if s.session == session {
			s.session = nil
		}
		close(session.done)
		s.mu.Unlock()
	}()
}
func (rpc *rpcServer) CloseSession(ctx context.Context, r *wire.CloseSessionRequest) (*wire.CloseSessionResponse, error) {
	s := rpc.server
	owner, err := s.identity(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.session == nil || s.session.id != r.SessionId {
		s.mu.Unlock()
		return &wire.CloseSessionResponse{}, nil
	}
	session, err := s.sessionLocked(r.SessionId, owner)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.beginCloseLocked(session)
	s.mu.Unlock()
	select {
	case <-session.done:
		return &wire.CloseSessionResponse{}, nil
	case <-ctx.Done():
		return nil, status.FromContextError(ctx.Err()).Err()
	}
}
