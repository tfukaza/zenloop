//go:build darwin || linux

package shell_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestShellCancellationKillsDescendants(t *testing.T) {
	dir := t.TempDir()
	alive := filepath.Join(dir, "alive")
	if err := syscall.Mkfifo(alive, 0600); err != nil {
		t.Fatal(err)
	}
	// A reader still blocked in open when the test ends is released by a writer.
	t.Cleanup(func() {
		if writer, err := os.OpenFile(alive, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = writer.Close()
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tc := tooltest.Context(t, dir)
	tc.Context = ctx
	done := make(chan error, 1)
	go func() {
		_, err := (shell.Shell{}).Execute(tc, args(map[string]string{"command": "(exec sleep 600 >alive) & wait"}))
		done <- err
	}()
	// Opening the FIFO returns once the descendant holds its write end.
	opened := make(chan *os.File, 1)
	go func() {
		reader, err := os.Open(alive)
		if err != nil {
			t.Error(err)
		}
		opened <- reader
	}()
	var reader *os.File
	select {
	case reader = <-opened:
	case <-time.After(5 * time.Second):
		t.Fatal("descendant did not start")
	}
	if reader == nil {
		t.FailNow()
	}
	defer reader.Close()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("shell did not cancel")
	}
	// The read ends only when every holder of the write end has exited.
	exited := make(chan error, 1)
	go func() {
		_, err := reader.Read(make([]byte, 1))
		exited <- err
	}()
	select {
	case err := <-exited:
		if err != io.EOF {
			t.Fatalf("descendant wrote or read failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("descendant survived cancellation")
	}
}
