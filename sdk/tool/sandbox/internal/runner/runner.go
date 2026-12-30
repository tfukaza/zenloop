// Package runner implements the isolated Python/shell supervisor.
// The launcher backend, not this runner, enforces OS isolation.
package runner

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/wire"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
)

//go:embed zenloop_tools.py
var pythonModule []byte

// Run owns one script, its local bridge, and all transport goroutines. Closing
// input cancels execution. The caller must close input when canceling its context.
func Run(ctx context.Context, input io.ReadCloser, output io.Writer, loopback bool) error {
	start, err := wire.Read(input)
	if err != nil {
		return err
	}
	if start.Protocol != wire.ProtocolVersion || start.MaxPayloadBytes < 1 || start.MaxPayloadBytes > (1<<31)-1-(64<<10) || start.Type != wire.FrameStart || (start.Mode != wire.ModePython && start.Mode != wire.ModeShell) || len(start.Source) > wire.MaxPayload {
		return fmt.Errorf("invalid execution request")
	}
	if start.Catalog == nil {
		start.Catalog = []model.ToolDefinition{}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	dir, err := os.MkdirTemp("", "zenloop-runner-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "zenloop_tools.py"), pythonModule, 0600); err != nil {
		return err
	}
	network, address := "unix", filepath.Join(dir, "tools.sock")
	if loopback {
		network, address = "tcp4", "127.0.0.1:0"
	}
	listener, err := net.Listen(network, address)
	if err != nil {
		return err
	}
	defer listener.Close()
	frameLimit := wire.FrameLimit(start.MaxPayloadBytes)
	writer := &wire.Writer{W: output, Limit: frameLimit}
	var emitted []model.ContentPart
	emittedBytes := 0
	var mu sync.Mutex
	var sendMu sync.Mutex
	pending := map[uint64]chan wire.Frame{}
	var next atomic.Uint64
	var workers sync.WaitGroup
	transportDone := make(chan struct{})
	go func() {
		defer close(transportDone)
		defer cancel()
		for {
			f, err := wire.ReadLimit(input, frameLimit)
			if err != nil {
				return
			}
			if f.Type != wire.FrameResult {
				return
			}
			mu.Lock()
			ch := pending[f.ID]
			mu.Unlock()
			if ch == nil {
				return
			}
			select {
			case ch <- f:
			case <-ctx.Done():
				return
			}
		}
	}()
	localSlots := make(chan struct{}, 8)
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			select {
			case localSlots <- struct{}{}:
			default:
				_ = conn.Close()
				continue
			}
			workers.Go(func() {
				defer func() { <-localSlots }()
				defer conn.Close()
				stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
				defer stop()
				reader := bufio.NewReader(io.LimitReader(conn, int64(frameLimit)+1))
				b, err := reader.ReadBytes('\n')
				if err != nil || len(b) > frameLimit {
					return
				}
				var request wire.Frame
				if json.Unmarshal(b, &request) != nil {
					_ = json.NewEncoder(conn).Encode(map[string]any{"error": map[string]string{"message": "invalid tool request content"}})
					return
				}
				if request.Type == wire.FrameEmitImage {
					var failure string
					if len(request.Content) != 1 || request.Content[0].Image.Empty() {
						failure = "emit_image requires one image part"
					} else {
						mu.Lock()
						encodedPart, _ := json.Marshal(request.Content[0])
						if emittedBytes+len(encodedPart)+1 > start.MaxPayloadBytes {
							failure = "emitted images exceed sandbox payload limit"
						} else {
							emitted = append(emitted, request.Content[0])
							emittedBytes += len(encodedPart) + 1
						}
						mu.Unlock()
					}
					if failure != "" {
						_ = json.NewEncoder(conn).Encode(map[string]any{"error": map[string]string{"message": failure}})
					} else {
						_ = json.NewEncoder(conn).Encode(map[string]any{"data": map[string]any{}})
					}
					return
				}
				if request.Type == wire.FrameList {
					_ = json.NewEncoder(conn).Encode(map[string]any{"data": start.Catalog, "error": nil})
					return
				}
				if request.Type == wire.FrameDescribe {
					var found any
					for _, d := range start.Catalog {
						if d.Name() == request.Name {
							found = d
							break
						}
					}
					if found == nil {
						_ = json.NewEncoder(conn).Encode(map[string]any{"error": map[string]string{"message": "tool is unavailable"}})
					} else {
						_ = json.NewEncoder(conn).Encode(map[string]any{"data": found})
					}
					return
				}
				if request.Type != wire.FrameCall || len(request.Arguments) > start.MaxPayloadBytes {
					return
				}
				ch := make(chan wire.Frame, 1)
				sendMu.Lock()
				mu.Lock()
				request.ID = next.Add(1)
				pending[request.ID] = ch
				mu.Unlock()
				sendErr := writer.Write(request)
				sendMu.Unlock()
				defer func() { mu.Lock(); delete(pending, request.ID); mu.Unlock() }()
				if sendErr != nil {
					cancel()
					return
				}
				select {
				case response := <-ch:
					_ = json.NewEncoder(conn).Encode(response)
				case <-ctx.Done():
					return
				}
			})
		}
	}()
	var command *exec.Cmd
	if start.Mode == wire.ModePython {
		command = exec.CommandContext(ctx, "python3", "-c", start.Source)
	} else {
		command = exec.CommandContext(ctx, "bash", "--noprofile", "--norc", "-c", start.Source)
	}
	command.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + dir, "LANG=C.UTF-8", "PYTHONPATH=" + dir, "PYTHONDONTWRITEBYTECODE=1", "ZENLOOP_FRAME_LIMIT=" + fmt.Sprint(frameLimit), "ZENLOOP_TOOL_SOCKET=" + listener.Addr().String(), "ZENLOOP_TOOL_NETWORK=" + network}
	stdout, stderr := &capture{}, &capture{}
	command.Stdout = stdout
	command.Stderr = stderr
	command.WaitDelay = 250 * time.Millisecond
	runErr := command.Run()
	out := shell.ShellOutput{Stdout: stdout.text(), Stderr: stderr.text(), ExitCode: -1, StdoutTruncated: stdout.truncated, StderrTruncated: stderr.truncated}
	if command.ProcessState != nil {
		out.ExitCode = command.ProcessState.ExitCode()
	}
	var publicError *model.ToolError
	if runErr != nil && !errors.Is(runErr, exec.ErrWaitDelay) {
		publicError = &model.ToolError{Message: fmt.Sprintf("command exited with code %d", out.ExitCode)}
		if start.Mode == wire.ModeShell && errors.Is(runErr, exec.ErrNotFound) {
			publicError = &model.ToolError{Message: "bash is unavailable in the execution environment"}
		}
	}
	cancel()
	_ = listener.Close()
	<-acceptDone
	workers.Wait()
	err = writer.Write(wire.Frame{Type: wire.FrameExit, Output: &out, Error: publicError, Content: emitted})
	_ = input.Close()
	<-transportDone
	return err
}

type capture struct {
	data      []byte
	truncated bool
}

func (c *capture) Write(b []byte) (int, error) {
	keep := min(len(b), wire.MaxOutput-len(c.data))
	c.data = append(c.data, b[:keep]...)
	c.truncated = c.truncated || keep < len(b)
	return len(b), nil
}
func (c *capture) text() string {
	text := strings.ToValidUTF8(string(c.data), "\uFFFD")
	if len(text) > wire.MaxOutput {
		text = text[:wire.MaxOutput]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
		c.truncated = true
	}
	return text
}
