package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/wire"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

type backendFunc func(context.Context, string) (Process, error)

func (f backendFunc) Start(ctx context.Context, workspace string) (Process, error) {
	return f(ctx, workspace)
}

// pipeProcess is a test transport, not an isolation implementation.
type pipeProcess struct {
	input           *io.PipeWriter
	output          io.ReadCloser
	runnerInput     *io.PipeReader
	runnerOutput    *io.PipeWriter
	done            chan struct{}
	runErr          error
	once            sync.Once
	closeErr        error
	closed          atomic.Int32
	cleanupCanceled atomic.Bool
	cleanupDeadline atomic.Bool
}

func newPipeProcess(t *testing.T, run func(io.ReadCloser, io.Writer) error) *pipeProcess {
	input, stdin := io.Pipe()
	stdout, output := io.Pipe()
	p := &pipeProcess{input: stdin, output: stdout, runnerInput: input, runnerOutput: output, done: make(chan struct{})}
	go func() { p.runErr = run(input, output); _ = output.Close(); close(p.done) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = p.Close(ctx)
	})
	return p
}
func (p *pipeProcess) Stdin() io.WriteCloser { return p.input }
func (p *pipeProcess) Stdout() io.ReadCloser { return p.output }
func (p *pipeProcess) Close(ctx context.Context) error {
	p.closed.Add(1)
	p.cleanupCanceled.Store(ctx.Err() != nil)
	_, deadline := ctx.Deadline()
	p.cleanupDeadline.Store(deadline)
	p.once.Do(func() {
		_ = p.input.Close()
		_ = p.output.Close()
		_ = p.runnerInput.Close()
		_ = p.runnerOutput.Close()
	})
	select {
	case <-p.done:
		return errors.Join(p.runErr, p.closeErr)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func executeTestCode(t *testing.T, ctx context.Context, backend Backend) (json.RawMessage, error) {
	t.Helper()
	e, err := New(Config{Backend: backend})
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	value, err := e.CodeTool().Execute(tool.Context{Context: ctx, Files: files}, json.RawMessage(`{"code":"print('must not run on host')"}`))
	return value.Data, err
}

func TestBackendStructuredProtocol(t *testing.T) {
	trapDir := t.TempDir()
	marker := filepath.Join(trapDir, "invoked")
	for _, name := range []string{"docker", "podman"} {
		script := "#!/bin/sh\nprintf called >> '" + strings.ReplaceAll(marker, "'", "'\"'\"'") + "'\nexit 97\n"
		if err := os.WriteFile(filepath.Join(trapDir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", trapDir)
	t.Setenv("DOCKER_HOST", "invalid://not-a-daemon")
	t.Setenv("DOCKER_CONTEXT", "missing")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	partialErr := errors.New("partial failure")
	lookup, err := tooltest.New("lookup", "lookup", func(tool.Context, struct{}) (tool.TextResult, error) {
		return tool.TextResult{Text: "retained"}, partialErr
	})
	if err != nil {
		t.Fatal(err)
	}
	var process *pipeProcess
	backend := backendFunc(func(_ context.Context, dir string) (Process, error) {
		if dir != files.WorkingDir() {
			return nil, errors.New("wrong workspace")
		}
		process = newPipeProcess(t, func(input io.ReadCloser, output io.Writer) error {
			start, err := wire.Read(input)
			if err != nil {
				return err
			}
			if start.Type != "start" || start.Mode != "python" || start.Source != "script" || len(start.Catalog) != 1 || start.Catalog[0].Name() != "lookup" || start.Catalog[0].OutputSchema().Len() == 0 {
				return errors.New("incorrect start frame")
			}
			def := start.Catalog[0]
			params, _ := json.Marshal(def.Parameters())
			schema, _ := json.Marshal(def.OutputSchema())
			if string(params) != `{"additionalProperties":false,"properties":{},"required":[],"type":"object"}` || string(schema) != `{"additionalProperties":false,"properties":{"text":{"type":"string"}},"required":["text"],"type":"object"}` {
				return errors.New("incorrect catalog schemas")
			}
			w := &wire.Writer{W: output}
			if err = w.Write(wire.Frame{Type: "call", ID: 1, Name: "lookup", Arguments: json.RawMessage(`{}`)}); err != nil {
				return err
			}
			result, err := wire.Read(input)
			if err != nil {
				return err
			}
			if result.Type != "result" || result.ID != 1 || string(result.Data) != `{"text":"retained"}` || result.Error == nil || result.Error.Message != partialErr.Error() {
				return errors.New("incorrect partial result")
			}
			return w.Write(wire.Frame{Type: "exit", Output: &builtin.ShellOutput{Stdout: "adapter result", ExitCode: 0}})
		})
		return process, nil
	})
	e, err := New(Config{Backend: backend, Tools: []tool.Tool{lookup}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := e.CodeTool().Execute(tool.Context{Context: ctx, Files: files}, json.RawMessage(`{"code":"script"}`))
	var out builtin.ShellOutput
	if err != nil || json.Unmarshal(data.Data, &out) != nil || out.Stdout != "adapter result" {
		t.Fatalf("data=%v err=%v", data, err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("container executable invoked: %v", err)
	}
	if process.closed.Load() != 1 {
		t.Fatalf("Close calls=%d", process.closed.Load())
	}
}

func TestBackendStartupFailureAndCancellation(t *testing.T) {
	sentinel := errors.New("startup failed")
	data, err := executeTestCode(t, t.Context(), backendFunc(func(context.Context, string) (Process, error) { return nil, sentinel }))
	if data != nil || !errors.Is(err, sentinel) {
		t.Fatalf("data=%v err=%v", data, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	done := make(chan error, 1)
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	e, err := New(Config{Backend: backendFunc(func(c context.Context, _ string) (Process, error) { close(started); <-c.Done(); return nil, c.Err() })})
	if err != nil {
		t.Fatal(err)
	}
	waiting, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		_, err := e.CodeTool().Execute(tool.Context{Context: waiting, Files: files}, json.RawMessage(`{"code":"script"}`))
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

type observedWriteCloser struct {
	io.WriteCloser
	entered chan struct{}
	once    sync.Once
}

func (w *observedWriteCloser) Write(b []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	return w.WriteCloser.Write(b)
}

type blockedProcess struct {
	*pipeProcess
	stdin io.WriteCloser
}

func (p *blockedProcess) Stdin() io.WriteCloser { return p.stdin }

func TestBackendCancellationUnblocksInitialWrite(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	p := newPipeProcess(t, func(input io.ReadCloser, _ io.Writer) error { <-ctx.Done(); return nil })
	defer p.Close(context.WithoutCancel(ctx))
	cleanupErr := errors.New("cleanup after cancellation failed")
	p.closeErr = cleanupErr
	backend := backendFunc(func(context.Context, string) (Process, error) {
		return &blockedProcess{p, &observedWriteCloser{WriteCloser: p.input, entered: started}}, nil
	})
	done := make(chan error, 1)
	// The read side intentionally never consumes the initial frame.
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	e, err := New(Config{Backend: backend})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, err := e.CodeTool().Execute(tool.Context{Context: ctx, Files: files}, json.RawMessage(`{"code":"script"}`))
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || !errors.Is(err, cleanupErr) {
			t.Fatalf("lost cancellation or cleanup error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("initial write blocked cancellation")
	}
	if p.closed.Load() != 1 || p.cleanupCanceled.Load() || !p.cleanupDeadline.Load() {
		t.Fatalf("cleanup: calls=%d canceled=%v deadline=%v", p.closed.Load(), p.cleanupCanceled.Load(), p.cleanupDeadline.Load())
	}
}

func TestBackendCleanupPreservesResultAndErrors(t *testing.T) {
	cleanupErr := errors.New("cleanup failed")
	for _, test := range []struct {
		name     string
		frame    wire.Frame
		wantData bool
		wantErr  string
	}{
		{"success", wire.Frame{Type: "exit", Output: &builtin.ShellOutput{Stdout: "retained"}}, true, ""},
		{"command error", wire.Frame{Type: "exit", Output: &builtin.ShellOutput{Stdout: "retained", ExitCode: 7}, Error: &model.ToolError{Message: "command exited with code 7"}}, true, "command exited with code 7"},
		{"malformed", wire.Frame{Type: "unexpected"}, false, "invalid sandbox message"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			p := newPipeProcess(t, func(input io.ReadCloser, out io.Writer) error {
				if _, err := wire.Read(input); err != nil {
					return err
				}
				return (&wire.Writer{W: out}).Write(test.frame)
			})
			p.closeErr = cleanupErr
			data, err := executeTestCode(t, ctx, backendFunc(func(context.Context, string) (Process, error) { return p, nil }))
			if (data != nil) != test.wantData || !errors.Is(err, cleanupErr) || (test.wantErr != "" && !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("data=%v err=%v", data, err)
			}
			if test.wantData {
				var out builtin.ShellOutput
				if json.Unmarshal(data, &out) != nil || out.Stdout != "retained" || out.ExitCode != test.frame.Output.ExitCode {
					t.Fatalf("partial output changed: %v", data)
				}
			}
			if p.closed.Load() != 1 || p.cleanupCanceled.Load() || !p.cleanupDeadline.Load() {
				t.Fatalf("invalid cleanup lifecycle")
			}
		})
	}
}

func TestBridgeFileToolsUseProcessFilesystem(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	parent := t.TempDir()
	dir := filepath.Join(parent, "working")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside")
	if err := os.WriteFile(outside, []byte("outside fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	backend := backendFunc(func(context.Context, string) (Process, error) {
		return newPipeProcess(t, func(input io.ReadCloser, output io.Writer) error {
			start, err := wire.Read(input)
			if err != nil {
				return err
			}
			if start.Type != "start" {
				return errors.New("missing start frame")
			}
			writer := &wire.Writer{W: output}
			for i, path := range []string{outside, "../outside"} {
				args, err := json.Marshal(map[string]string{"path": path})
				if err != nil {
					return err
				}
				if err := writer.Write(wire.Frame{Type: "call", ID: uint64(i + 1), Name: "read", Arguments: args}); err != nil {
					return err
				}
				result, err := wire.Read(input)
				if err != nil {
					return err
				}
				var read builtin.ReadFileOutput
				if err := json.Unmarshal(result.Data, &read); err != nil {
					return err
				}
				if result.Type != "result" || result.ID != uint64(i+1) || result.Error != nil || read.Text != "1: outside fixture\n" {
					return errors.New("outside host file unavailable through bridge")
				}
			}
			return writer.Write(wire.Frame{Type: "exit", Output: &builtin.ShellOutput{Stdout: "passed", ExitCode: 0}})
		}), nil
	})
	executor, err := New(Config{Backend: backend, Tools: []tool.Tool{builtin.ReadFile{}}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := executor.CodeTool().Execute(tool.Context{Context: ctx, Files: files}, json.RawMessage(`{"code":"script"}`))
	var out builtin.ShellOutput
	if err != nil || json.Unmarshal(data.Data, &out) != nil || out.Stdout != "passed" {
		t.Fatalf("data=%v error=%v", data, err)
	}
}
