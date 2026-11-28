package broker_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/broker"
	wire "github.com/tfukaza/zenloop/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func demoTLS(t *testing.T) (*tls.Config, map[string]*tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Broker test CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	sign := func(serial int64, identity string, expired bool) tls.Certificate {
		leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
		if identity == "server" {
			cert.DNSNames = []string{"broker"}
			cert.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		} else {
			uri, _ := url.Parse("spiffe://zenloop.demo/workload/" + identity)
			cert.URIs = []*url.URL{uri}
			cert.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		}
		if expired {
			cert.NotAfter = now.Add(-time.Minute)
		}
		raw, err := x509.CreateCertificate(rand.Reader, cert, ca, &leafKey.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{raw}, PrivateKey: leafKey}
	}
	server := &tls.Config{Certificates: []tls.Certificate{sign(2, "server", false)}, ClientCAs: roots}
	clients := map[string]*tls.Config{}
	for i, name := range []string{"lead", "worker", "stranger", "expired"} {
		clients[name] = &tls.Config{RootCAs: roots, ServerName: "broker", MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{sign(int64(i+3), name, name == "expired")}}
	}
	clients["missing"] = &tls.Config{RootCAs: roots, ServerName: "broker", MinVersion: tls.VersionTLS13}
	return server, clients
}

func tlsHTTP(t *testing.T, cfg *tls.Config) *http.Client {
	t.Helper()
	transport := &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 3 * time.Second}
}

func tlsCall(t *testing.T, client *http.Client, endpoint, path string, request wire.Request) wire.Response {
	t.Helper()
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Post(endpoint+path, "application/json", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result wire.Response
	if err = json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestTLSWorkloadIsolationAndRecovery(t *testing.T) {
	serverTLS, clients := demoTLS(t)
	g := startBroker(t, func(c *broker.Config) {
		c.SocketPath = ""
		c.ListenAddress = "127.0.0.1:0"
		c.TLSConfig = serverTLS
		c.AllowedClientIdentities = []string{"spiffe://zenloop.demo/workload/lead", "spiffe://zenloop.demo/workload/worker"}
	})
	endpoint := "https://" + g.server.Addr().String()
	lead, worker := tlsHTTP(t, clients["lead"]), tlsHTTP(t, clients["worker"])
	opened := tlsCall(t, lead, endpoint, wire.OpenPath, wire.Request{Protocol: wire.ProtocolVersion, Namespace: "test"})
	if opened.Error() != nil || opened.Client == "" {
		t.Fatalf("valid baseline rejected: %+v", opened)
	}
	for _, name := range []string{"missing", "stranger", "expired"} {
		t.Run(name, func(t *testing.T) {
			client := tlsHTTP(t, clients[name])
			response, err := client.Post(endpoint+wire.OpenPath, "application/json", bytes.NewBufferString(`{}`))
			if err == nil {
				response.Body.Close()
				t.Fatal("invalid client completed HTTP request")
			}
		})
	}
	// A foreign CA must fail even when its leaf has an allowed URI.
	_, foreign := demoTLS(t)
	foreign["lead"].RootCAs = clients["lead"].RootCAs
	// Mutating caller-owned inputs cannot change the running service's trust.
	originalDER := bytes.Clone(serverTLS.Certificates[0].Certificate[0])
	originalRoots := serverTLS.ClientCAs.Clone()
	serverTLS.Certificates[0].Certificate[0][0] ^= 0xff
	g.cfg.AllowedClientIdentities[0] = "spiffe://zenloop.demo/workload/stranger"
	foreignLeaf, err := x509.ParseCertificate(foreign["lead"].Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	serverTLS.ClientCAs.AddCert(foreignLeaf)
	if result := tlsCall(t, lead, endpoint, wire.HeartbeatPath, wire.Request{Protocol: wire.ProtocolVersion, Namespace: "test", Client: opened.Client, Secret: opened.Secret}); result.Error() != nil {
		t.Fatalf("snapshot changed valid client access: %+v", result)
	}
	response, err := tlsHTTP(t, foreign["lead"]).Get(endpoint + wire.EventsPath)
	if err == nil {
		response.Body.Close()
		t.Fatal("foreign CA client admitted")
	}
	copy(serverTLS.Certificates[0].Certificate[0], originalDER)
	serverTLS.ClientCAs = originalRoots
	g.cfg.AllowedClientIdentities[0] = "spiffe://zenloop.demo/workload/lead"
	response, err = (&http.Client{Timeout: 3 * time.Second}).Get("http://" + g.server.Addr().String() + wire.OpenPath)
	if err == nil {
		response.Body.Close()
		if response.StatusCode < 400 {
			t.Fatal("plaintext request admitted")
		}
	}
	request := wire.Request{Protocol: wire.ProtocolVersion, Namespace: "test", Client: opened.Client, Secret: opened.Secret}
	check := func() {
		t.Helper()
		if r := tlsCall(t, lead, endpoint, wire.HeartbeatPath, request); r.Error() != nil {
			t.Fatalf("valid heartbeat: %+v", r)
		}
		if r := tlsCall(t, worker, endpoint, wire.HeartbeatPath, request); r.Code != wire.Expired {
			t.Fatalf("foreign heartbeat admitted: %+v", r)
		}
		operation := request
		operation.Kind = "reserve_ids"
		operation.ReserveCount = 1
		operation.Sequence = 1
		if r := tlsCall(t, worker, endpoint, wire.OperationPath, operation); r.Code != wire.Expired {
			t.Fatalf("foreign operation admitted: %+v", r)
		}
		req, _ := http.NewRequest(http.MethodGet, endpoint+wire.EventsPath, nil)
		req.Header.Set("X-Zenloop-Protocol", strconv.Itoa(wire.ProtocolVersion))
		req.Header.Set("X-Zenloop-Client", opened.Client)
		req.Header.Set("X-Zenloop-Namespace", "test")
		req.Header.Set("Authorization", "Bearer "+opened.Secret)
		result, err := worker.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer result.Body.Close()
		var event wire.Notification
		if err = json.NewDecoder(result.Body).Decode(&event); err != nil {
			t.Fatal(err)
		}
		if event.Code != wire.Expired || event.Ready {
			t.Fatalf("foreign notifications leaked: %+v", event)
		}
	}
	check()
	g.cfg.ListenAddress = g.server.Addr().String()
	g.stop(t)
	g.start(t)
	check()
	for i, kind := range []string{"host_queues", "begin_host_delete"} {
		operation := request
		operation.Sequence = uint64(i + 1)
		operation.Kind = kind
		if result := tlsCall(t, lead, endpoint, wire.OperationPath, operation); !errors.Is(result.Error(), messaging.ErrDenied) {
			t.Fatalf("host operation %s admitted: %+v", kind, result)
		}
	}
}

func TestTLSConfigurationRejectsVerificationOverrides(t *testing.T) {
	serverTLS, _ := demoTLS(t)
	for _, kind := range []string{"client-config", "certificate", "connection", "peer", "insecure", "empty-certificate"} {
		t.Run(kind, func(t *testing.T) {
			candidate := serverTLS.Clone()
			switch kind {
			case "client-config":
				candidate.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) { return serverTLS, nil }
			case "certificate":
				candidate.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &serverTLS.Certificates[0], nil }
			case "connection":
				candidate.VerifyConnection = func(tls.ConnectionState) error { return nil }
			case "peer":
				candidate.VerifyPeerCertificate = func([][]byte, [][]*x509.Certificate) error { return nil }
			case "insecure":
				candidate.InsecureSkipVerify = true
			case "empty-certificate":
				candidate.Certificates = []tls.Certificate{{}}
			}
			base := t.TempDir()
			_, err := broker.Start(t.Context(), broker.Config{ListenAddress: "127.0.0.1:0", TLSConfig: candidate, AllowedClientIdentities: []string{"spiffe://zenloop.demo/workload/lead"}, Namespace: "test", DataDir: filepath.Join(base, "data"), ValkeyBinary: filepath.Join(base, "not-used"), Messaging: queueConfig(), MaxClients: 16, MaxPendingChannelOperations: 64})
			if !errors.Is(err, messaging.ErrInvalidArgument) {
				t.Fatalf("unsafe TLS config reached service startup: %v", err)
			}
		})
	}
}
