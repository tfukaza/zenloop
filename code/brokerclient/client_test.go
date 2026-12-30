package brokerclient

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	wire "github.com/tfukaza/zenloop/code/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLateRegistrationCannotOutliveClient(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(context.Canceled)
	ready := make(chan struct{})
	close(ready)
	c := &Client{ctx: ctx, cancel: cancel, cfg: Config{RecoveryTimeout: time.Second}, frame: 64 << 10, gate: make(chan struct{}, 1), online: ready, connected: true, agents: make(map[messaging.QueueID]*agent)}
	c.gate <- struct{}{}
	c.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		// A transport may return an already completed response as cancellation races.
		cancel(messaging.ErrClosed)
		data, _ := json.Marshal(wire.Response{Protocol: wire.ProtocolVersion, Inbox: "late-inbox"})
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	_, _ = c.Register(t.Context(), "late-agent")
	c.wg.Wait()
	if len(c.agents) != 0 {
		t.Fatal("registration survived lifetime cancellation")
	}
}

func TestOversizePublishRejectsBeforeTransport(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(context.Canceled)
	ready := make(chan struct{})
	close(ready)
	c := &Client{ctx: ctx, cancel: cancel, messageLimit: 8, cfg: Config{RecoveryTimeout: time.Second}, frame: 64 << 10, gate: make(chan struct{}, 1), online: ready}
	c.gate <- struct{}{}
	calls := 0
	c.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		data, _ := json.Marshal(wire.Failure(messaging.ErrTooLarge))
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	a := &agent{client: c, valid: true}
	if _, err := a.Publish(ctx, "target", messaging.Outgoing{Body: "ninebytes"}); !errors.Is(err, messaging.ErrTooLarge) {
		t.Fatal(err)
	}
	c.wg.Wait()
	if calls != 0 || c.seq != 0 || c.ctx.Err() != nil {
		t.Fatal("oversize candidate submitted or closed client")
	}
	if err := a.check(); err != nil {
		t.Fatal("oversize candidate invalidated handle:", err)
	}
}

func TestSubscribeSnapshotsOptionsBeforeQueuedRPC(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(context.Canceled)
		ready := make(chan struct{})
		close(ready)
		c := &Client{ctx: ctx, cancel: cancel, cfg: Config{RecoveryTimeout: time.Second}, frame: 64 << 10, gate: make(chan struct{}, 1), online: ready, connected: true}
		c.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			var q wire.Request
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				return nil, err
			}
			if q.Options == nil || q.Options.Echo == nil || !*q.Options.Echo {
				t.Error("queued subscription borrowed caller's mutable option")
			}
			data, _ := json.Marshal(wire.Response{Protocol: wire.ProtocolVersion, Queue: "team"})
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
		})}
		a := &agent{client: c, id: "a", inbox: "inbox", valid: true}
		echo := true
		done := make(chan error, 1)
		go func() { _, err := a.Subscribe(ctx, "team", messaging.ChannelOptions{Echo: &echo}); done <- err }()
		synctest.Wait()
		echo = false
		c.gate <- struct{}{}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		c.wg.Wait()
	})
}

func connectionCertificates(t *testing.T) (tls.Certificate, tls.Certificate, *x509.CertPool) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(root)
	issue := func(serial int64, usage x509.ExtKeyUsage) tls.Certificate {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		template := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, ExtKeyUsage: []x509.ExtKeyUsage{usage}, KeyUsage: x509.KeyUsageDigitalSignature, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
		der, err := x509.CreateCertificate(rand.Reader, template, root, private.Public(), key)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: private}
	}
	return issue(2, x509.ExtKeyUsageServerAuth), issue(3, x509.ExtKeyUsageClientAuth), pool
}

func TestConnectionConfiguration(t *testing.T) {
	_, cert, pool := connectionCertificates(t)
	valid := func() Config {
		return Config{Endpoint: "https://broker:8443", Namespace: "test", TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: pool}}
	}
	tests := map[string]func(*Config){
		"neither":         func(c *Config) { c.Endpoint = "" },
		"both":            func(c *Config) { c.SocketPath = "/tmp/broker.sock" },
		"plaintext":       func(c *Config) { c.Endpoint = "http://broker" },
		"path":            func(c *Config) { c.Endpoint += "/path" },
		"query":           func(c *Config) { c.Endpoint += "?token=secret" },
		"empty query":     func(c *Config) { c.Endpoint += "?" },
		"userinfo":        func(c *Config) { c.Endpoint = "https://user@broker" },
		"socket with TLS": func(c *Config) { c.SocketPath = "/tmp/broker.sock"; c.Endpoint = "" },
		"malformed certificate": func(c *Config) {
			c.TLSConfig.Certificates = []tls.Certificate{{Certificate: [][]byte{[]byte("invalid")}, PrivateKey: cert.PrivateKey}}
		},
		"verification callback":   func(c *Config) { c.TLSConfig.VerifyConnection = func(tls.ConnectionState) error { return nil } },
		"no TLS":                  func(c *Config) { c.TLSConfig = nil },
		"no certificate":          func(c *Config) { c.TLSConfig.Certificates = nil },
		"insecure":                func(c *Config) { c.TLSConfig.InsecureSkipVerify = true },
		"wrong hostname override": func(c *Config) { c.TLSConfig.ServerName = "other" },
		"old TLS":                 func(c *Config) { c.TLSConfig.MaxVersion = tls.VersionTLS12 },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := valid()
			change(&cfg)
			_, err := New(t.Context(), cfg)
			if !errors.Is(err, messaging.ErrInvalidArgument) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestHTTPSConnectionAndCertificateSnapshot(t *testing.T) {
	serverCert, clientCert, pool := connectionCertificates(t)
	var authenticated atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.TLS.Version != tls.VersionTLS13 {
			t.Error("request was not authenticated TLS1.3")
			http.Error(w, "unauthenticated", 403)
			return
		}
		authenticated.Add(1)
		if r.URL.Path == wire.EventsPath {
			w.Header().Set("Content-Type", "application/x-ndjson")
			_ = json.NewEncoder(w).Encode(wire.Notification{Ready: true})
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		response := wire.Response{Protocol: wire.ProtocolVersion}
		if r.URL.Path == wire.OpenPath {
			response.Client = "test-client"
			response.Secret = "test-secret"
			response.HeartbeatInterval = int64(time.Hour)
			response.LeaseDuration = int64(2 * time.Hour)
			response.MaxFrameBytes = 65536
			response.MaxMessageBytes = 1024
		}
		_ = json.NewEncoder(w).Encode(response)
	})
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool, MinVersion: tls.VersionTLS13}
	server.StartTLS()
	defer server.Close()
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { proxied.Add(1); http.Error(w, "unexpected proxy", 502) }))
	defer proxy.Close()
	t.Setenv("HTTPS_PROXY", proxy.URL)
	cfg := Config{Endpoint: server.URL, Namespace: "test", TLSConfig: &tls.Config{Certificates: []tls.Certificate{clientCert}, RootCAs: pool}}
	client, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close(context.Background())
	if client.transport.Proxy != nil || client.eventTransport.Proxy != nil {
		t.Fatal("Broker transports must ignore environment proxies")
	}
	// Force a fresh handshake after destroying the caller's certificate bytes.
	cfg.TLSConfig.Certificates[0].Certificate[0][0] ^= 0xff
	cfg.TLSConfig.RootCAs = x509.NewCertPool()
	client.transport.CloseIdleConnections()
	if _, err := client.post(t.Context(), wire.HeartbeatPath, client.request("heartbeat")); err != nil {
		t.Fatal("snapshot failed fresh TLS connection:", err)
	}
	if err := client.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if authenticated.Load() < 4 || proxied.Load() != 0 {
		t.Fatalf("authenticated=%d proxy=%d", authenticated.Load(), proxied.Load())
	}
}

func TestHTTPSRejectsWrongServerIdentity(t *testing.T) {
	serverCert, clientCert, pool := connectionCertificates(t)
	var requests atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1) }))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	server.StartTLS()
	defer server.Close()
	for _, name := range []string{"trust", "hostname"} {
		t.Run(name, func(t *testing.T) {
			cfg := Config{Endpoint: server.URL, Namespace: "test", TLSConfig: &tls.Config{Certificates: []tls.Certificate{clientCert}, RootCAs: pool}}
			if name == "trust" {
				cfg.TLSConfig.RootCAs = x509.NewCertPool()
			} else {
				cfg.Endpoint = strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
			}
			_, err := New(t.Context(), cfg)
			if name == "trust" {
				var verification x509.UnknownAuthorityError
				if !errors.As(err, &verification) {
					t.Fatalf("expected trust verification failure, got %v", err)
				}
			} else {
				var verification x509.HostnameError
				if !errors.As(err, &verification) {
					t.Fatalf("expected hostname verification failure, got %v", err)
				}
			}
		})
	}
	if requests.Load() != 0 {
		t.Fatal("unverified server received Broker request")
	}
}

func TestHTTPSDoesNotFollowRedirects(t *testing.T) {
	serverCert, clientCert, pool := connectionCertificates(t)
	var followed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { followed.Add(1) }))
	defer target.Close()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	server.StartTLS()
	defer server.Close()
	_, err := New(t.Context(), Config{Endpoint: server.URL, Namespace: "test", TLSConfig: &tls.Config{Certificates: []tls.Certificate{clientCert}, RootCAs: pool}})
	if err == nil || followed.Load() != 0 {
		t.Fatalf("redirect err=%v followed=%d", err, followed.Load())
	}
}

func TestConfirmedEmptyConsumeNeedsNoAbort(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	ready := make(chan struct{})
	close(ready)
	c := &Client{ctx: ctx, cancel: cancel, cfg: Config{RecoveryTimeout: time.Second}, frame: 64 << 10,
		gate: make(chan struct{}, 1), online: ready, connected: true, agents: make(map[messaging.QueueID]*agent)}
	c.gate <- struct{}{}
	t.Cleanup(func() { cancel(context.Canceled); c.wg.Wait() })
	a := &agent{client: c, id: "receiver", inbox: "inbox", valid: true}
	var operations []string
	c.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var request wire.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			return nil, err
		}
		operations = append(operations, request.Kind)
		data, err := json.Marshal(wire.Response{Protocol: wire.ProtocolVersion})
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	for range 2 {
		n, err := a.Consume(t.Context(), messaging.ReadOptions{MaxMessages: 1, MaxBytes: 1024}, func(context.Context, []messaging.Message) error {
			t.Error("empty handler ran")
			return nil
		})
		if n != 0 || err != nil {
			t.Fatalf("empty consume: %d %v", n, err)
		}
	}
	if !slices.Equal(operations, []string{"begin_consume", "begin_consume"}) {
		t.Fatalf("empty consume operations: %v", operations)
	}
}

func TestConsumeCleanupFailureClosesClient(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	ready := make(chan struct{})
	close(ready)
	c := &Client{ctx: ctx, cancel: cancel, cfg: Config{RecoveryTimeout: time.Second}, frame: 64 << 10,
		messageLimit: 1024, gate: make(chan struct{}, 1), online: ready, connected: true,
		agents: make(map[messaging.QueueID]*agent)}
	c.gate <- struct{}{}
	t.Cleanup(func() { cancel(context.Canceled); c.wg.Wait() })
	a := &agent{client: c, id: "receiver", inbox: "inbox", valid: true}
	c.agents[a.inbox] = a
	c.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var request wire.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			return nil, err
		}
		response := wire.Response{Protocol: wire.ProtocolVersion}
		switch request.Kind {
		case "begin_consume":
			response.Messages = []wire.Message{{ID: "message", From: []byte("sender"), Queue: "inbox", Body: []byte("retain"), Urgency: messaging.Normal}}
		case "abort_consume":
			response = wire.Failure(messaging.ErrBusy)
			response.Protocol = wire.ProtocolVersion
		default:
			t.Errorf("unexpected transport operation after failed cleanup: %s", request.Kind)
		}
		data, err := json.Marshal(response)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	failure := errors.New("save rejected")
	n, err := a.Consume(t.Context(), messaging.ReadOptions{MaxMessages: 1, MaxBytes: 1024}, func(_ context.Context, messages []messaging.Message) error {
		if len(messages) != 1 || messages[0].ID != "message" || messages[0].Body != "retain" {
			t.Errorf("unexpected reserved batch: %+v", messages)
		}
		return failure
	})
	if n != 0 || !errors.Is(err, failure) {
		t.Fatalf("cleanup replaced original save failure: %d %v", n, err)
	}
	if _, err := a.Publish(t.Context(), "target", messaging.Outgoing{Body: "unsafe retry"}); !errors.Is(err, messaging.ErrClosed) {
		t.Fatalf("unreleased reservation left a healthy client: %v", err)
	}
	if !errors.Is(c.cause(), messaging.ErrBusy) {
		t.Fatalf("terminal cause lost failed abort: %v", c.cause())
	}
}

type observedBody struct {
	io.Reader
	closed bool
}

func (b *observedBody) Close() error { b.closed = true; return nil }

func TestRemoteResponseBoundsAndCompletion(t *testing.T) {
	valid, err := json.Marshal(wire.Response{Protocol: wire.ProtocolVersion, Messages: []wire.Message{{ID: "message", Body: []byte{0, 255, 128, 10}}}})
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("body read failed")
	for _, tc := range []struct {
		name      string
		data      []byte
		limit     int64
		length    int64
		readError error
		valid     bool
	}{
		{"exact unknown length", valid, int64(len(valid)), -1, nil, true},
		{"wrong content length", valid, int64(len(valid)), 1, nil, true},
		{"over limit", valid, int64(len(valid) - 1), -1, nil, false},
		{"trailing whitespace", append(bytes.Clone(valid), '\n', ' '), int64(len(valid) + 2), -1, nil, true},
		{"whitespace over limit", append(bytes.Clone(valid), '\n', ' '), int64(len(valid) + 1), -1, nil, false},
		{"second value", append(bytes.Clone(valid), []byte(" {}")...), int64(len(valid) + 3), -1, nil, false},
		{"trailing junk", append(bytes.Clone(valid), '!'), int64(len(valid) + 1), -1, nil, false},
		{"truncated", valid[:len(valid)-1], int64(len(valid)), -1, nil, false},
		{"read error after JSON", valid, int64(len(valid) + 1), -1, failure, false},
		{"protocol mismatch", []byte(`{"Protocol":99}`), 1024, -1, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reader io.Reader = bytes.NewReader(tc.data)
			if tc.readError != nil {
				reader = io.MultiReader(reader, failingReader{tc.readError})
			}
			body := &observedBody{Reader: iotest.OneByteReader(reader)}
			c := &Client{frame: tc.limit, http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_ = r.Body.Close()
				return &http.Response{StatusCode: 200, Header: make(http.Header), ContentLength: tc.length, Body: body}, nil
			})}}
			got, err := c.post(t.Context(), wire.OperationPath, wire.Request{})
			if (err == nil) != tc.valid || !body.closed {
				t.Fatalf("response err=%v closed=%t", err, body.closed)
			}
			if tc.readError != nil && !errors.Is(err, tc.readError) {
				t.Fatalf("lost read error: %v", err)
			}
			if tc.valid && (len(got.Messages) != 1 || !bytes.Equal(got.Messages[0].Body, []byte{0, 255, 128, 10})) {
				t.Fatalf("response bytes changed: %+v", got)
			}
		})
	}
}

func TestRemoteResponseFinalBytesWithReadError(t *testing.T) {
	failure := errors.New("final read failed")
	body := &observedBody{Reader: &finalErrorReader{data: []byte(`{"Protocol":1} `), err: failure}}
	c := &Client{frame: 1024, http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		_ = r.Body.Close()
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: body}, nil
	})}}
	if _, err := c.post(t.Context(), wire.OperationPath, wire.Request{}); !errors.Is(err, failure) || !body.closed {
		t.Fatalf("final read error=%v closed=%t", err, body.closed)
	}
}

type finalErrorReader struct {
	data []byte
	err  error
}

func (r *finalErrorReader) Read(p []byte) (int, error) {
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) == 0 {
		return n, r.err
	}
	return n, nil
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func BenchmarkRemoteResponseRead(b *testing.B) {
	for _, count := range []int{0, 1, 32} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			want := wire.Response{Protocol: wire.ProtocolVersion, Messages: make([]wire.Message, count)}
			for i := range want.Messages {
				want.Messages[i] = wire.Message{ID: "message", From: []byte("sender"), Queue: "inbox", Body: []byte(strings.Repeat("x", 16<<10))}
			}
			if count == 0 {
				want.Messages = nil
			}
			data, err := json.Marshal(want)
			if err != nil {
				b.Fatal(err)
			}
			c := &Client{frame: 64 << 20, http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_ = r.Body.Close()
				return &http.Response{StatusCode: 200, Header: make(http.Header), ContentLength: -1, Body: io.NopCloser(bytes.NewReader(data))}, nil
			})}}
			got, err := c.post(b.Context(), wire.OperationPath, wire.Request{})
			if err != nil || !reflect.DeepEqual(got, want) {
				b.Fatalf("response mismatch err=%v", err)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				if _, err := c.post(b.Context(), wire.OperationPath, wire.Request{}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
