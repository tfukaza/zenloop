//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/tfukaza/zenloop/sdk/credential"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// readAuthChunk polls the caller-owned descriptor, so cancellation needs no
// detached reader and never closes or changes the caller's file description.
func readAuthChunk(ctx context.Context, file *os.File, data []byte) (int, error) {
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		fds := []unix.PollFd{{Fd: int32(file.Fd()), Events: unix.POLLIN}}
		if _, err := unix.Poll(fds, 50); err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return 0, err
		}
		if fds[0].Revents == 0 {
			continue
		}
		if fds[0].Revents&unix.POLLNVAL != 0 {
			return 0, os.ErrClosed
		}
		n, err := unix.Read(int(file.Fd()), data)
		if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
			continue
		}
		if n == 0 && err == nil {
			return 0, io.EOF
		}
		if n < 0 {
			n = 0
		}
		return n, err
	}
}

func readAuthFile(ctx context.Context, file *os.File) ([]byte, error) {
	var data []byte
	var chunk [4096]byte
	for len(data) <= credential.MaxBytes {
		limit := min(len(chunk), credential.MaxBytes+1-len(data))
		n, err := readAuthChunk(ctx, file, chunk[:limit])
		data = append(data, chunk[:n]...)
		if err == io.EOF {
			return data, nil
		}
		if err != nil {
			return nil, err
		}
	}
	return data, nil
}

func readTerminalKey(ctx context.Context, file *os.File, output io.Writer, provider string) (key string, err error) {
	original, err := term.MakeRaw(int(file.Fd()))
	if err != nil {
		return "", fmt.Errorf("cannot disable terminal echo")
	}
	defer func() {
		if restoreErr := term.Restore(int(file.Fd()), original); restoreErr != nil {
			key = ""
			err = errors.Join(err, fmt.Errorf("cannot restore terminal state"))
		}
		_, _ = fmt.Fprint(output, "\r\n")
	}()
	if _, err = fmt.Fprintf(output, "API key for %s: ", provider); err != nil {
		return "", err
	}
	var data []byte
	var next [1]byte
	for {
		_, err = readAuthChunk(ctx, file, next[:])
		if err == io.EOF {
			return credential.Validate(string(data))
		}
		if err != nil {
			return "", authReadError{err}
		}
		switch next[0] {
		case '\r', '\n':
			return credential.Validate(string(data))
		case 3:
			return "", context.Canceled
		case 4:
			return credential.Validate(string(data))
		case 8, 127:
			if len(data) > 0 {
				data = data[:len(data)-1]
			}
		default:
			data = append(data, next[0])
			if len(data) > credential.MaxBytes {
				return "", fmt.Errorf("credential exceeds 64 KiB")
			}
		}
	}
}
