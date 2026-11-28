//go:build darwin || linux

package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestHeadlessTerminalWithoutArgumentsShowsHelp(t *testing.T) {
	_, slave := openAuthPTY(t)
	var out, diagnostics bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- run(t.Context(), nil, slave, &out, &diagnostics) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "Usage: zlc") || !strings.Contains(out.String(), "-p") {
			t.Fatalf("help=%q", out.String())
		}
		if diagnostics.Len() != 0 {
			t.Fatalf("unexpected stderr: %s", diagnostics.String())
		}
	case <-time.After(3 * time.Second):
		slave.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("terminal reader did not stop after closing input")
		}
		t.Fatal("terminal invocation blocked reading stdin")
	}
}
