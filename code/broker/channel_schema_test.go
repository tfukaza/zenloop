package broker_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/broker"
	wire "github.com/tfukaza/zenloop/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/valkey-io/valkey-go"
)

func TestChannelConfigBoundsBeforeStartup(t *testing.T) {
	base := t.TempDir()
	cfg := broker.Config{SocketPath: filepath.Join(base, "broker.sock"), DataDir: filepath.Join(base, "data"), Namespace: "test", ValkeyBinary: filepath.Join(base, "not-used"), MaxClients: 2, MaxPendingChannelOperations: 64, Messaging: queueConfig()}
	for _, kind := range []string{"pending-zero", "pending-negative", "discovery-frame", "discovery-overflow"} {
		t.Run(kind, func(t *testing.T) {
			candidate := cfg
			switch kind {
			case "pending-zero":
				candidate.MaxPendingChannelOperations = 0
			case "pending-negative":
				candidate.MaxPendingChannelOperations = -1
			case "discovery-frame":
				candidate.Messaging.Limits.MaxChannels = 1 << 20
			case "discovery-overflow":
				candidate.Messaging.Limits.MaxChannels = int(^uint(0) >> 1)
			}
			if s, err := broker.Start(t.Context(), candidate); !errors.Is(err, messaging.ErrInvalidArgument) {
				if s != nil {
					_ = s.Close(t.Context())
				}
				t.Fatalf("invalid bound admitted: %v", err)
			}
		})
	}
}

func TestProtocolVersionRejectedBeforeClientAdmission(t *testing.T) {
	g := startBroker(t, func(c *broker.Config) { c.MaxClients = 1 })
	for _, version := range []int{0, 1, 3, 99} {
		r := rawCall(t, g.cfg.SocketPath, wire.OpenPath, wire.Request{Protocol: version, Namespace: g.cfg.Namespace})
		if !errors.Is(r.Error(), messaging.ErrUnsupported) || r.Client != "" {
			t.Fatalf("protocol %d admitted: %+v", version, r)
		}
	}
	if r := rawOpen(t, g); r.Protocol != wire.ProtocolVersion {
		t.Fatalf("handshake version %+v", r)
	}
}

func TestIncompatibleStoreRejectedWithoutClearing(t *testing.T) {
	g := startBroker(t, nil)
	c := privateValkey(t, g)
	current, err := c.Do(t.Context(), c.B().Get().Key("zlc-broker:contract").Build()).ToString()
	if err != nil {
		t.Fatal(err)
	}
	var contract map[string]json.RawMessage
	if err = json.Unmarshal([]byte(current), &contract); err != nil {
		t.Fatal(err)
	}
	if string(contract["Version"]) != "2" {
		t.Fatalf("unexpected current version: %s", contract["Version"])
	}
	incompatibleContract := strings.Replace(current, `"Version":2`, `"Version":99`, 1)
	if incompatibleContract == current {
		t.Fatal("store version was not replaced")
	}
	if err := c.Do(t.Context(), c.B().Set().Key("zlc-broker:contract").Value(incompatibleContract).Build()).Error(); err != nil {
		t.Fatal(err)
	}
	incompatibleStream := "zlc-broker:{" + g.cfg.Namespace + "}:q:test-inbox:1"
	storedBody := base64.StdEncoding.EncodeToString([]byte("unread durable message"))
	if err := c.Do(t.Context(), c.B().Xadd().Key(incompatibleStream).Id("*").FieldValue().FieldValue("id", "test-message").FieldValue("from", base64.StdEncoding.EncodeToString([]byte("test-owner"))).FieldValue("body", storedBody).Build()).Error(); err != nil {
		t.Fatal(err)
	}
	c.Close()
	g.stop(t)
	if s, err := broker.Start(t.Context(), g.cfg); err == nil {
		_ = s.Close(t.Context())
		t.Fatal("incompatible store silently reset")
	}
	stop := startRawValkey(t, g)
	defer stop()
	c = privateValkey(t, g)
	defer c.Close()
	for key, want := range map[string]string{"zlc-broker:contract": incompatibleContract} {
		got, err := c.Do(t.Context(), c.B().Get().Key(key).Build()).ToString()
		if err != nil || got != want {
			t.Fatalf("incompatible data altered %s=%q %v", key, got, err)
		}
	}
	entries, err := c.Do(t.Context(), c.B().Xrange().Key(incompatibleStream).Start("-").End("+").Build()).AsXRange()
	if err != nil || len(entries) != 1 || entries[0].FieldValues["id"] != "test-message" || entries[0].FieldValues["body"] != storedBody {
		t.Fatalf("queued message altered %+v %v", entries, err)
	}
}

func TestUnrecognizedStoreRejectedWithoutInitializing(t *testing.T) {
	g := startBroker(t, nil)
	c := privateValkey(t, g)
	const contract = "zlc-broker:contract"
	const foreign = "zg:contract"
	if err := c.Do(t.Context(), c.B().Del().Key(contract).Build()).Error(); err != nil {
		t.Fatal(err)
	}
	if err := c.Do(t.Context(), c.B().Set().Key(foreign).Value("foreign data").Build()).Error(); err != nil {
		t.Fatal(err)
	}
	c.Close()
	g.stop(t)
	if s, err := broker.Start(t.Context(), g.cfg); err == nil {
		_ = s.Close(t.Context())
		t.Fatal("unrecognized store silently initialized")
	} else if !strings.Contains(err.Error(), "unrecognized zlc-broker store") {
		t.Fatalf("unexpected startup failure: %v", err)
	}
	stop := startRawValkey(t, g)
	defer stop()
	c = privateValkey(t, g)
	defer c.Close()
	if err := c.Do(t.Context(), c.B().Get().Key(contract).Build()).Error(); !valkey.IsValkeyNil(err) {
		t.Fatalf("new store contract lookup: %v", err)
	}
	got, err := c.Do(t.Context(), c.B().Get().Key(foreign).Build()).ToString()
	if err != nil || got != "foreign data" {
		t.Fatalf("foreign data = %q, %v", got, err)
	}
}

func startRawValkey(t *testing.T, g *brokerFixture) func() {
	t.Helper()
	socket := filepath.Join(g.cfg.DataDir, "v.sock")
	cmd := exec.Command(g.cfg.ValkeyBinary, "--port", "0", "--unixsocket", socket, "--unixsocketperm", "600", "--dir", g.cfg.DataDir, "--save", "", "--appendonly", "yes", "--appendfsync", "always", "--daemonize", "no")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	joined := make(chan struct{})
	go func() { _ = cmd.Wait(); close(joined) }()
	stop := func() { _ = cmd.Process.Kill(); <-joined }
	t.Cleanup(stop)
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	retry := time.NewTicker(10 * time.Millisecond)
	defer retry.Stop()
	for {
		conn, err := net.DialTimeout("unix", socket, 50*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return stop
		}
		select {
		case <-retry.C:
		case <-deadline.C:
			t.Fatal("standalone Valkey startup timeout")
			return stop
		case <-joined:
			t.Fatal("standalone Valkey exited")
			return stop
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
			return stop
		}
	}
}
