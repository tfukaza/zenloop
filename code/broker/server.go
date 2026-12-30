// Package broker implements the optional Unix-socket or authenticated TLS messaging service.
// Inspired by Kaleado's https://github.com/Kaleado/nqueue and
// https://github.com/Kaleado/nchat; independently implemented in Go.
package broker

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	wire "github.com/tfukaza/zenloop/code/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

// Server owns the service listener and private Valkey instance. Restart with the
// same configuration and DataDir to resume live clients; this does not restore
// a crashed ZenLoop process or transact with external conversation storage.
type Server struct {
	cfg      Config
	process  *valkeyProcess
	store    *store
	ctx      context.Context
	cancel   context.CancelFunc
	http     *http.Server
	listener net.Listener
	mu       sync.Mutex
	closing  bool
	requests sync.WaitGroup
	workers  sync.WaitGroup
	done     chan struct{}
}

// Start explicitly enables a single messaging service. It starts or adopts
// its verified private Valkey, loads durable state, and returns once listening.
// It refuses incompatible persisted configuration and concurrent data writers.
func Start(ctx context.Context, cfg Config) (*Server, error) {
	if ctx == nil {
		return nil, fmt.Errorf("%w: backend context", messaging.ErrInvalidArgument)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := cfg.resolve(); err != nil {
		return nil, err
	}
	owned, cancel := context.WithCancel(ctx)
	p, err := startValkey(owned, cfg)
	if err != nil {
		cancel()
		return nil, err
	}
	fail := func(err error) (*Server, error) {
		cancel()
		stop, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		if p.cmd != nil {
			_ = p.stop(stop)
		} else {
			p.client.Close()
			_ = p.lock.Close()
		}
		return nil, err
	}
	st, err := loadStore(owned, p, cfg)
	if err != nil {
		return fail(err)
	}
	listener, err := cfg.listen()
	if err != nil {
		return fail(err)
	}
	s := &Server{cfg: cfg, process: p, store: st, ctx: owned, cancel: cancel, listener: listener, done: make(chan struct{})}
	s.http = &http.Server{Handler: http.HandlerFunc(s.serve), ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 8 << 10}
	s.workers.Add(2)
	go func() {
		defer s.workers.Done()
		err := s.http.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			cancel()
		}
	}()
	go s.expireLeases()
	if p.cmd != nil {
		s.workers.Add(1)
		go func() {
			defer s.workers.Done()
			select {
			case <-p.exited:
				cancel()
			case <-owned.Done():
			}
		}()
	}
	context.AfterFunc(owned, s.shutdown)
	return s, nil
}

// Addr reports the Unix socket or the actual TCP address when the OS selects the port.
func (s *Server) Addr() net.Addr { return s.listener.Addr() }

// Done closes after service shutdown and owned-process cleanup finish.
func (s *Server) Done() <-chan struct{} { return s.done }

// Close permanently stops admission. Its context bounds only joining; subsequent
// calls may join cleanup after a timeout. Durable queue state is preserved.
func (s *Server) Close(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("%w: wait context", messaging.ErrInvalidArgument)
	}
	s.cancel()
	select {
	case <-s.done:
		return nil
	default:
	}
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *Server) shutdown() {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	_ = s.http.Close()
	s.requests.Wait()
	s.workers.Wait()
	s.emit(s.ctx, messaging.Event{Kind: messaging.Closed, Count: s.store.count, Bytes: s.store.bytes})
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 5*time.Second)
	defer cancel()
	_ = s.process.stop(cleanup)
	close(s.done)
}
func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		http.Error(w, "closed", http.StatusServiceUnavailable)
		return
	}
	s.requests.Add(1)
	s.mu.Unlock()
	defer s.requests.Done()
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(s.ctx, cancel)
	defer func() { stop(); cancel() }()
	identity, err := s.peerIdentity(r)
	if err != nil {
		http.Error(w, "client identity denied", http.StatusForbidden)
		return
	}
	ctx = context.WithValue(ctx, peerIdentityKey{}, identity)
	r = r.WithContext(ctx)
	if r.URL.Path == wire.EventsPath {
		s.events(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second))
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.frameBytes())
	req, err := wire.DecodeRequest(r.Body)
	if err != nil {
		s.write(w, wire.Failure(messaging.ErrInvalidArgument))
		return
	}
	if req.Protocol != wire.ProtocolVersion {
		s.write(w, wire.Failure(messaging.ErrUnsupported))
		return
	}
	switch r.URL.Path {
	case wire.OpenPath:
		s.write(w, s.open(ctx, req))
	case wire.HeartbeatPath:
		s.write(w, s.heartbeat(ctx, req))
	case wire.OperationPath:
		s.write(w, s.operation(ctx, req))
	default:
		http.NotFound(w, r)
	}
}
func (s *Server) write(w http.ResponseWriter, result wire.Response) {
	result = boundedResult(result)
	result.Protocol = wire.ProtocolVersion
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
func (s *Server) fatal(err error) {
	if err != nil {
		s.cancel()
	}
}
func (s *Server) open(ctx context.Context, r wire.Request) wire.Response {
	st := s.store
	st.mu.Lock()
	defer st.mu.Unlock()
	if ctx.Err() != nil {
		return wire.Failure(ctx.Err())
	}
	if r.Namespace != s.cfg.Namespace {
		return wire.Failure(messaging.ErrDenied)
	}
	if err := s.expireLocked(ctx, time.Now().UnixNano()); err != nil {
		s.fatal(err)
		return wire.Response{Code: wire.Unavailable, Detail: "storage unavailable; reconcile operation after restart"}
	}
	if len(st.clients) >= s.cfg.MaxClients {
		return wire.Failure(messaging.ErrFull)
	}
	c := &clientState{Principal: requestIdentity(ctx), ID: rand.Text(), Secret: rand.Text(), Expires: time.Now().Add(s.cfg.LeaseDuration).UnixNano(), Runtime: runtimeState(s.ctx)}
	if err := s.persist([][]string{st.saveClient(c), st.saveLease(c)}); err != nil {
		s.fatal(err)
		return wire.Response{Code: wire.Unavailable, Detail: "storage unavailable; reconcile operation after restart"}
	}
	st.clients[c.ID] = c
	return wire.Response{Protocol: wire.ProtocolVersion, Client: c.ID, Secret: c.Secret, HeartbeatInterval: int64(s.cfg.HeartbeatInterval), LeaseDuration: int64(s.cfg.LeaseDuration), MaxFrameBytes: s.cfg.frameBytes(), MaxMessageBytes: s.cfg.Messaging.Limits.MaxMessageBytes}
}
func (s *Server) auth(ctx context.Context, r wire.Request) (*clientState, wire.Response) {
	c := s.store.clients[r.Client]
	if r.Namespace != s.cfg.Namespace || c == nil || c.Principal != requestIdentity(ctx) || subtle.ConstantTimeCompare([]byte(c.Secret), []byte(r.Secret)) != 1 {
		return nil, wire.Response{Code: wire.Expired, Detail: "client absent or fenced"}
	}
	if c.Expires <= time.Now().UnixNano() {
		if err := s.discard(c); err != nil {
			s.fatal(err)
			return nil, wire.Response{Code: wire.Unavailable, Detail: "storage unavailable; reconcile operation after restart"}
		}
		return nil, wire.Response{Code: wire.Expired, Detail: "client lease expired"}
	}
	return c, wire.Response{}
}
func (s *Server) heartbeat(ctx context.Context, r wire.Request) wire.Response {
	st := s.store
	st.mu.Lock()
	defer st.mu.Unlock()
	c, res := s.auth(ctx, r)
	if c == nil {
		return res
	}
	next := *c
	next.Expires = time.Now().Add(s.cfg.LeaseDuration).UnixNano()
	if err := s.persist([][]string{st.saveLease(&next)}); err != nil {
		s.fatal(err)
		return wire.Response{Code: wire.Unavailable, Detail: "storage unavailable; reconcile operation after restart"}
	}
	c.Expires = next.Expires
	return wire.Response{}
}
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("X-Zenloop-Protocol") != strconv.Itoa(wire.ProtocolVersion) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_ = json.NewEncoder(w).Encode(wire.Notification{Code: "unsupported"})
		return
	}
	req := wire.Request{Protocol: wire.ProtocolVersion, Client: r.Header.Get("X-Zenloop-Client"), Namespace: r.Header.Get("X-Zenloop-Namespace"), Secret: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")}
	st := s.store
	st.mu.Lock()
	c, res := s.auth(r.Context(), req)
	var changed, lifecycle <-chan struct{}
	var arrival uint64
	if c != nil {
		changed = c.Runtime.changed
		lifecycle = c.Runtime.lifecycle
		arrival = c.Runtime.arrival
	}
	st.mu.Unlock()
	w.Header().Set("Content-Type", "application/x-ndjson")
	enc := json.NewEncoder(w)
	control := http.NewResponseController(w)
	send := func(n wire.Notification) error {
		_ = control.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if err := enc.Encode(n); err != nil {
			return err
		}
		return control.Flush()
	}
	if c == nil {
		_ = send(wire.Notification{Code: res.Code})
		return
	}
	if err := send(wire.Notification{Ready: true}); err != nil {
		return
	}
	for {
		lifecycleOnly := false
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		case <-lifecycle:
			lifecycleOnly = true
		}
		st.mu.Lock()
		current := st.clients[c.ID]
		if current != c {
			st.mu.Unlock()
			_ = send(wire.Notification{Code: wire.Expired})
			return
		}
		var inboxes []messaging.QueueID
		if changed != c.Runtime.changed {
			for inbox, generation := range c.Runtime.inboxes {
				if generation > arrival {
					inboxes = append(inboxes, inbox)
				}
			}
		}
		lifeChanged := lifecycle != c.Runtime.lifecycle
		arrival = c.Runtime.arrival
		changed = c.Runtime.changed
		lifecycle = c.Runtime.lifecycle
		st.mu.Unlock()
		for _, inbox := range inboxes {
			if err := send(wire.Notification{Inbox: inbox}); err != nil {
				return
			}
		}
		if lifeChanged || lifecycleOnly {
			if err := send(wire.Notification{Lifecycle: true}); err != nil {
				return
			}
		}

	}
}

// wakeLocked retains each live inbox's latest arrival for independent stream
// cursors. A slow or reconnecting stream never drains another stream's notices.
func (s *Server) wakeLocked(inbox messaging.QueueID) {
	a := s.store.inboxes[inbox]
	if a == nil {
		return
	}
	c := s.store.clients[a.Client]
	if c == nil {
		return
	}
	runtime := c.Runtime
	if runtime.arrival == ^uint64(0) {
		s.fatal(errors.New("notification generation exhausted"))
		return
	}
	runtime.arrival++
	if runtime.inboxes == nil {
		runtime.inboxes = make(map[messaging.QueueID]uint64)
	}
	runtime.inboxes[inbox] = runtime.arrival
	close(runtime.changed)
	runtime.changed = make(chan struct{})
}
func (s *Server) expireLocked(ctx context.Context, now int64) error {
	for _, c := range s.store.clients {
		if c.Expires <= now {
			if err := s.discard(c); err != nil {
				return err
			}
		}
	}
	return nil
}
func (s *Server) expireLeases() {
	defer s.workers.Done()
	timer := time.NewTicker(s.cfg.HeartbeatInterval)
	defer timer.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-timer.C:
			s.store.mu.Lock()
			err := s.expireLocked(s.ctx, time.Now().UnixNano())
			s.store.mu.Unlock()
			if err != nil {
				s.fatal(err)
				return
			}
		}
	}
}

// persist finishes an admitted write under the service lifetime, so a lost HTTP
// caller cannot turn a known durable mutation into inconsistent cached state.
func (s *Server) persist(commands [][]string) error {
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	return s.store.commit(ctx, commands)
}

func (s *Server) discard(c *clientState) error {
	m := s.change()
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	for _, a := range s.store.agents {
		if a.Client == c.ID {
			if err := m.removeAgent(ctx, a); err != nil {
				return err
			}
		}
	}
	for _, p := range s.store.pending {
		if p.Client == c.ID {
			m.reopen(p)
			m.pending[p.Token] = nil
			m.wakeChannel(p.Queue)
		}
	}
	if err := m.pin(c.Replay, -1); err != nil {
		return err
	}
	if err := m.prepare(); err != nil {
		return err
	}
	m.commands = append(m.commands, []string{"HDEL", s.store.prefix + "clients", c.ID}, []string{"HDEL", s.store.prefix + "leases", c.ID})
	if err := s.persist(m.commands); err != nil {
		return err
	}
	m.apply()
	delete(s.store.clients, c.ID)
	c.Runtime.cancel()
	close(c.Runtime.changed)
	c.Runtime.changed = make(chan struct{})
	close(c.Runtime.lifecycle)
	c.Runtime.lifecycle = make(chan struct{})
	return nil
}

func (s *Server) lifecycleLocked(client string) {
	if c := s.store.clients[client]; c != nil {
		close(c.Runtime.lifecycle)
		c.Runtime.lifecycle = make(chan struct{})
	}
}

// Config is snapshotted at Start. Callback captures remain application-owned.
// The service owns one namespace and private Valkey instance. Queue policy runs
// here; remote consumption handlers run in the calling ZenLoop process.
type Config struct {
	// SocketPath selects the private same-user Unix transport.
	SocketPath string
	// ListenAddress selects the authenticated TLS transport instead of SocketPath.
	ListenAddress string
	// TLSConfig supplies static Certificates and ClientCAs. Keys must remain immutable.
	TLSConfig *tls.Config
	// AllowedClientIdentities lists exact URI SAN identities admitted over TLS.
	AllowedClientIdentities []string
	Namespace               string
	DataDir                 string
	ValkeyBinary            string
	Messaging               messaging.Config
	MaxClients              int
	// MaxPendingChannelOperations bounds durable unsubscribe/delete wait state.
	MaxPendingChannelOperations int
	// HeartbeatInterval defaults to five seconds and LeaseDuration to sixty.
	// Expiry fences the client and discards its registrations and pending inboxes.
	HeartbeatInterval time.Duration
	LeaseDuration     time.Duration
	// MaxReadMessages and MaxReadBytes bound server batches. Smaller caller budgets
	// still apply. Zero defaults to 64 and max(256 KiB, MaxMessageBytes).
	MaxReadMessages int
	MaxReadBytes    int
}

func (c *Config) resolve() error {
	if err := c.Messaging.Validate(); err != nil {
		return err
	}
	if err := c.resolveTransport(); err != nil {
		return err
	}
	if c.DataDir == "" || c.ValkeyBinary == "" || c.MaxClients <= 0 || c.MaxPendingChannelOperations <= 0 || !filepath.IsAbs(c.DataDir) || !filepath.IsAbs(c.ValkeyBinary) {
		return fmt.Errorf("%w: absolute data directory, Valkey executable and positive MaxClients/MaxPendingChannelOperations required", messaging.ErrInvalidArgument)
	}
	if c.Namespace == "" || len(c.Namespace) > 128 || !utf8.ValidString(c.Namespace) || strings.ContainsAny(c.Namespace, "{}\r\n") {
		return fmt.Errorf("%w: namespace", messaging.ErrInvalidArgument)
	}
	if c.HeartbeatInterval == 0 {
		c.HeartbeatInterval = 5 * time.Second
	}
	if c.LeaseDuration == 0 {
		c.LeaseDuration = 60 * time.Second
	}
	if c.HeartbeatInterval <= 0 || c.LeaseDuration <= c.HeartbeatInterval || c.LeaseDuration > time.Duration(math.MaxInt64/2) {
		return fmt.Errorf("%w: heartbeat must be positive and shorter than lease", messaging.ErrInvalidArgument)
	}
	if c.MaxReadMessages == 0 {
		c.MaxReadMessages = 64
	}
	if c.MaxReadBytes == 0 {
		c.MaxReadBytes = max(256<<10, c.Messaging.Limits.MaxMessageBytes)
	}
	if c.MaxReadMessages < 1 || c.MaxReadBytes < c.Messaging.Limits.MaxMessageBytes || c.MaxReadBytes > 16<<20 || c.MaxReadMessages > 16384 || c.Messaging.Limits.MaxMessageBytes > 16<<20 {
		return fmt.Errorf("%w: bounded read limits (up to 16 MiB and 16384 messages) required", messaging.ErrInvalidArgument)
	}
	if c.Messaging.DefaultChannelUrgency == messaging.Unspecified {
		c.Messaging.DefaultChannelUrgency = messaging.Normal
	}
	if c.Messaging.Limits.MaxChannels > ((64<<20)-(64<<10))/2048 || c.frameBytes() > 64<<20 {
		return fmt.Errorf("%w: channel discovery response exceeds frame limit", messaging.ErrInvalidArgument)
	}
	if c.Messaging.DefaultUrgency == messaging.Unspecified {
		c.Messaging.DefaultUrgency = messaging.Urgent
	}
	return nil
}

func (c Config) frameBytes() int64 {
	return max(int64(2*max(c.MaxReadBytes, c.Messaging.Limits.MaxMessageBytes)+1024*c.MaxReadMessages+64<<10), int64(c.Messaging.Limits.MaxChannels)*2048+64<<10)
}

type peerIdentityKey struct{}

func requestIdentity(ctx context.Context) string {
	identity, _ := ctx.Value(peerIdentityKey{}).(string)
	return identity
}

func (c *Config) resolveTransport() error {
	invalid := func() error {
		return fmt.Errorf("%w: select an absolute Unix socket or TLS listener with certificates, client CA and URI identity allowlist", messaging.ErrInvalidArgument)
	}
	if c.ListenAddress == "" {
		if !filepath.IsAbs(c.SocketPath) || c.TLSConfig != nil || len(c.AllowedClientIdentities) != 0 {
			return invalid()
		}
		return nil
	}
	if c.SocketPath != "" || c.TLSConfig == nil || len(c.TLSConfig.Certificates) == 0 || c.TLSConfig.ClientCAs == nil || len(c.AllowedClientIdentities) == 0 {
		return invalid()
	}
	if _, _, err := net.SplitHostPort(c.ListenAddress); err != nil {
		return invalid()
	}
	for _, id := range c.AllowedClientIdentities {
		uri, err := url.Parse(id)
		if err != nil || uri.Scheme == "" || uri.String() != id || uri.Fragment != "" {
			return invalid()
		}
	}
	// Only static certificate material is accepted; callbacks cannot replace verification.
	input := c.TLSConfig
	if input.GetConfigForClient != nil || input.GetCertificate != nil || input.VerifyConnection != nil || input.VerifyPeerCertificate != nil || input.InsecureSkipVerify {
		return invalid()
	}
	certificates := make([]tls.Certificate, len(input.Certificates))
	for i, certificate := range input.Certificates {
		if len(certificate.Certificate) == 0 || certificate.PrivateKey == nil {
			return invalid()
		}
		if _, err := x509.ParseCertificate(certificate.Certificate[0]); err != nil {
			return invalid()
		}
		certificates[i] = certificate
		certificates[i].SupportedSignatureAlgorithms = slices.Clone(certificate.SupportedSignatureAlgorithms)
		certificates[i].Certificate = make([][]byte, len(certificate.Certificate))
		for j, der := range certificate.Certificate {
			certificates[i].Certificate[j] = slices.Clone(der)
		}
		certificates[i].Leaf = nil
		certificates[i].OCSPStaple = slices.Clone(certificate.OCSPStaple)
		certificates[i].SignedCertificateTimestamps = make([][]byte, len(certificate.SignedCertificateTimestamps))
		for j, timestamp := range certificate.SignedCertificateTimestamps {
			certificates[i].SignedCertificateTimestamps[j] = slices.Clone(timestamp)
		}
	}
	c.AllowedClientIdentities = slices.Clone(c.AllowedClientIdentities)
	c.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: certificates, ClientCAs: input.ClientCAs.Clone(), ClientAuth: tls.RequireAndVerifyClientCert, NextProtos: []string{"http/1.1"}}
	c.TLSConfig.VerifyConnection = func(state tls.ConnectionState) error {
		_, err := verifiedIdentity(state, c.AllowedClientIdentities)
		return err
	}
	return nil
}

func (c Config) listen() (net.Listener, error) {
	if c.ListenAddress != "" {
		return tls.Listen("tcp", c.ListenAddress, c.TLSConfig)
	}
	if err := prepareSocket(c.SocketPath); err != nil {
		return nil, err
	}
	listener, err := net.Listen("unix", c.SocketPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(c.SocketPath, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func verifiedIdentity(state tls.ConnectionState, allowed []string) (string, error) {
	if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 {
		return "", errors.New("verified client certificate required")
	}
	uris := state.PeerCertificates[0].URIs
	if len(uris) != 1 || !slices.Contains(allowed, uris[0].String()) {
		return "", errors.New("client identity is not allowed")
	}
	return uris[0].String(), nil
}

func (s *Server) peerIdentity(r *http.Request) (string, error) {
	if s.cfg.ListenAddress == "" {
		return "", nil
	}
	if r.TLS == nil {
		return "", messaging.ErrDenied
	}
	return verifiedIdentity(*r.TLS, s.cfg.AllowedClientIdentities)
}

// hostOperation runs under the store lock, including lifecycle continuations.
func (s *Server) hostOperation(r wire.Request) bool {
	if r.Kind == "host_queues" || r.Kind == "begin_host_delete" {
		return true
	}
	if r.Kind == "finish_channel" || r.Kind == "cancel_channel" {
		p := s.store.pending[r.Token]
		return p != nil && p.Kind == "begin_host_delete"
	}
	return false
}
