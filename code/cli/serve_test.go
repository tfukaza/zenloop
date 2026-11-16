package main

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/api"
)

func TestServeReadinessAndParentEOF(t *testing.T) {
	in, writer := io.Pipe()
	out, reader := io.Pipe()
	defer in.Close()
	defer out.Close()
	done := make(chan error, 1)
	go func() { done <- runServe(t.Context(), []string{"--cwd", t.TempDir()}, in, reader, io.Discard) }()
	if _, err := io.WriteString(writer, "{\"token\":\"test-token\"}\n"); err != nil {
		t.Fatal(err)
	}
	var ready api.Ready
	if err := json.NewDecoder(out).Decode(&ready); err != nil {
		t.Fatal(err)
	}
	if ready.Version != 1 || ready.URL == "" {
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
func TestServeRejectsRemoteListen(t *testing.T) {
	if err := runServe(context.Background(), []string{"--listen", "0.0.0.0:0"}, nil, io.Discard, io.Discard); err == nil {
		t.Fatal("remote listener allowed")
	}
}
