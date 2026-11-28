package brokerclient

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/tfukaza/zenloop/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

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
