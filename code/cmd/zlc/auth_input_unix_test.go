//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

type authPromptWriter struct {
	ready  chan struct{}
	once   sync.Once
	buffer bytes.Buffer
}

func (w *authPromptWriter) Write(data []byte) (int, error) {
	n, err := w.buffer.Write(data)
	w.once.Do(func() { close(w.ready) })
	return n, err
}

func TestAuthTerminalInputMasksAndRestores(t *testing.T) {
	for _, cancelInput := range []bool{false, true} {
		t.Run(map[bool]string{false: "enter", true: "cancel"}[cancelInput], func(t *testing.T) {
			master, slave := openAuthPTY(t)
			initial, err := term.GetState(int(slave.Fd()))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			output := &authPromptWriter{ready: make(chan struct{})}
			type result struct {
				key string
				err error
			}
			done := make(chan result, 1)
			go func() { key, err := readTerminalKey(ctx, slave, output, "openai"); done <- result{key, err} }()
			select {
			case <-output.ready:
			case <-ctx.Done():
				t.Fatal("masked prompt did not become ready")
			}
			if cancelInput {
				cancel()
			} else {
				if _, err := master.Write([]byte("secret-terminal-key\n")); err != nil {
					t.Fatal(err)
				}
			}
			var got result
			select {
			case got = <-done:
			case <-time.After(4 * time.Second):
				t.Fatal("terminal reader did not join")
			}
			if cancelInput {
				if !errors.Is(got.err, context.Canceled) {
					t.Fatalf("cancel: %v", got.err)
				}
			} else if got.err != nil || got.key != "secret-terminal-key" {
				t.Fatalf("input result: %v", got.err)
			}
			restored, err := term.GetState(int(slave.Fd()))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(initial, restored) {
				t.Fatal("terminal state was not restored")
			}
			poll := []unix.PollFd{{Fd: int32(master.Fd()), Events: unix.POLLIN}}
			if _, err = unix.Poll(poll, 0); err != nil {
				t.Fatal(err)
			}
			if poll[0].Revents&unix.POLLIN != 0 {
				var data [256]byte
				n, _ := unix.Read(int(master.Fd()), data[:])
				if bytes.Contains(data[:n], []byte("secret-terminal-key")) {
					t.Fatal("key echoed to terminal")
				}
			}
			if bytes.Contains(output.buffer.Bytes(), []byte("secret-terminal-key")) {
				t.Fatal("key appeared in prompt output")
			}
		})
	}
}
