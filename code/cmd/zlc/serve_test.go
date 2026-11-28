package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/api"
)

func TestServeReadinessAndParentEOF(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	in, writer := io.Pipe()
	out, reader := io.Pipe()
	defer in.Close()
	defer out.Close()
	defer writer.Close()
	project := t.TempDir()
	done := make(chan error, 1)
	go func() { done <- runServe(t.Context(), []string{"--cwd", project}, in, reader, io.Discard) }()
	if _, err := io.WriteString(writer, "{\"token\":\"test-token\"}\n"); err != nil {
		t.Fatal(err)
	}
	var ready api.Ready
	if err := json.NewDecoder(out).Decode(&ready); err != nil {
		t.Fatal(err)
	}
	if ready.Version != api.Version || ready.URL == "" {
		t.Fatalf("%+v", ready)
	}
	writer.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker outlived parent")
	}
}

func TestServeBrokerStartupFailure(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"empty opt-in", []string{"--broker-namespace="}, "broker requires"},
		{"missing namespace", []string{"--broker-socket", "/broker.sock"}, "broker requires"},
		{"mixed transports", []string{"--broker-namespace", "test", "--broker-socket", "/broker.sock", "--broker-endpoint", "https://localhost"}, "exactly one"},
		{"TLS with socket", []string{"--broker-namespace", "test", "--broker-socket", "/broker.sock", "--broker-ca", "ca.pem"}, "TLS options require"},
		{"partial TLS", []string{"--broker-namespace", "test", "--broker-endpoint", "https://localhost"}, "requires --broker-ca"},
		{"unavailable broker", []string{"--broker-namespace", "test", "--broker-socket", filepath.Join(t.TempDir(), "missing.sock")}, "start project messaging"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout bytes.Buffer
			input := strings.NewReader("{\"token\":\"test-token\"}\n")
			err := runServe(t.Context(), test.args, input, &stdout, io.Discard)
			if err == nil || !strings.Contains(err.Error(), test.want) || stdout.Len() != 0 {
				t.Fatalf("error = %v, stdout = %q; want %q and no readiness", err, stdout.String(), test.want)
			}
		})
	}
}
func TestServeRejectsRemoteListen(t *testing.T) {
	if err := runServe(context.Background(), []string{"--listen", "0.0.0.0:0"}, nil, io.Discard, io.Discard); err == nil {
		t.Fatal("remote listener allowed")
	}
}
