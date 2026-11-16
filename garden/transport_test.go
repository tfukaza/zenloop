package garden

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"testing"

	wire "github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func TestTransportRejectsAmbiguousOrIncompleteConfiguration(t *testing.T) {
	for _, cfg := range []Config{
		{},
		{SocketPath: "relative"},
		{SocketPath: "/tmp/local.sock", ListenAddress: "127.0.0.1:8443"},
		{SocketPath: "/tmp/local.sock", TLSConfig: &tls.Config{}},
		{SocketPath: "/tmp/local.sock", AllowedClientIdentities: []string{"spiffe://demo/lead"}},
		{ListenAddress: "127.0.0.1:8443", TLSConfig: &tls.Config{}},
		{ListenAddress: "127.0.0.1:8443", TLSConfig: &tls.Config{Certificates: []tls.Certificate{{}}, ClientCAs: x509.NewCertPool()}, AllowedClientIdentities: []string{"spiffe://demo/lead"}},
	} {
		if err := cfg.resolveTransport(); !errors.Is(err, messaging.ErrInvalidArgument) {
			t.Fatalf("bad transport accepted: %+v, %v", cfg, err)
		}
	}
	local := Config{SocketPath: "/tmp/local.sock"}
	if err := local.resolveTransport(); err != nil {
		t.Fatal(err)
	}
}

func TestHostAdministrationIncludesPendingContinuations(t *testing.T) {
	server := &Server{store: &store{pending: map[string]*pendingState{"host": {Kind: "begin_host_delete"}, "agent": {Kind: "begin_delete"}}}}
	for _, test := range []struct {
		kind, token string
		deny        bool
	}{
		{"host_queues", "", true}, {"begin_host_delete", "", true},
		{"finish_channel", "host", true}, {"cancel_channel", "host", true},
		{"finish_channel", "agent", false}, {"cancel_channel", "agent", false},
		{"finish_channel", "unknown", false}, {"queues", "", false},
	} {
		if got := server.hostOperation(wire.Request{Kind: test.kind, Token: test.token}); got != test.deny {
			t.Fatalf("%s/%s host=%v", test.kind, test.token, got)
		}
	}
}
