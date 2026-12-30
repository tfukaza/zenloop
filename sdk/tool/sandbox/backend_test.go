package sandbox

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/wire"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/wordid"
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
			if start.Protocol != 1 {
				return errors.New("expected v1 start frame")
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
			return w.Write(wire.Frame{Type: "exit", Output: &shell.ShellOutput{Stdout: "adapter result", ExitCode: 0}})
		})
		return process, nil
	})
	e, err := New(Config{Backend: backend, Tools: []tool.Tool{lookup}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := e.CodeTool().Execute(tool.Context{Context: ctx, Files: files}, json.RawMessage(`{"code":"script"}`))
	var out shell.ShellOutput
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
		{"success", wire.Frame{Type: "exit", Output: &shell.ShellOutput{Stdout: "retained"}}, true, ""},
		{"command error", wire.Frame{Type: "exit", Output: &shell.ShellOutput{Stdout: "retained", ExitCode: 7}, Error: &model.ToolError{Message: "command exited with code 7"}}, true, "command exited with code 7"},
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
				var out shell.ShellOutput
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
				var read filetools.ReadFileOutput
				if err := json.Unmarshal(result.Data, &read); err != nil {
					return err
				}
				if result.Type != "result" || result.ID != uint64(i+1) || result.Error != nil || read.Text != "1: outside fixture\n" {
					return errors.New("outside host file unavailable through bridge")
				}
			}
			return writer.Write(wire.Frame{Type: "exit", Output: &shell.ShellOutput{Stdout: "passed", ExitCode: 0}})
		}), nil
	})
	executor, err := New(Config{Backend: backend, Tools: []tool.Tool{filetools.ReadFile{}}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := executor.CodeTool().Execute(tool.Context{Context: ctx, Files: files}, json.RawMessage(`{"code":"script"}`))
	var out shell.ShellOutput
	if err != nil || json.Unmarshal(data.Data, &out) != nil || out.Stdout != "passed" {
		t.Fatalf("data=%v error=%v", data, err)
	}
}

func TestRunnerUsesBash(t *testing.T) {
	missing := os.Getenv("ZENLOOP_TEST_RUNNER_MISSING_BASH")
	if missing != "" {
		if err := os.Setenv("PATH", missing); err != nil {
			t.Fatal(err)
		}
	} else if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("Bash unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	e, err := New(Config{Backend: runnerBackend{t: t}})
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	command := `items=(one two); [[ ${#items[@]} -eq 2 ]] && printf '%s' "${items[1]}"`
	if missing != "" {
		command = "printf ran > '" + strings.ReplaceAll(filepath.Join(missing, "marker"), "'", "'\"'\"'") + "'"
	}
	input, _ := json.Marshal(map[string]any{"command": command})
	data, err := e.ShellTool().Execute(tool.Context{Context: ctx, Files: files}, input)
	if missing != "" {
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "bash") {
			t.Fatalf("missing runner Bash: data=%v err=%v", data, err)
		}
		if _, err := os.Stat(filepath.Join(missing, "marker")); !os.IsNotExist(err) {
			t.Fatalf("fallback command ran: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	var out shell.ShellOutput
	if err := json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Stdout != "two" || out.Stderr != "" || out.ExitCode != 0 {
		t.Fatalf("runner used a different bash: %+v", out)
	}
	subCtx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	cmd := exec.CommandContext(subCtx, os.Args[0], "-test.run=^TestRunnerUsesBash$")
	cmd.Env = append(os.Environ(), "ZENLOOP_TEST_RUNNER_MISSING_BASH="+t.TempDir())
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("missing runner Bash subprocess: %v\n%v", err, output)
	}
}

func TestScriptsUseReadAndSearch(t *testing.T) {
	pythonAvailable(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	if _, err := files.WriteText(ctx, "main.go", "package sample\nvar target = 1\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := files.WriteText(ctx, "pages.txt", strings.Repeat("x\n", 2001)); err != nil {
		t.Fatal(err)
	}
	if _, err := files.WriteText(ctx, "two.txt", "hit\nhit\n"); err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Backend: runnerBackend{t: t}, Tools: []tool.Tool{filetools.ReadFile{}, filetools.Search{}, filetools.Glob{}}})
	if err != nil {
		t.Fatal(err)
	}
	source := `from zenloop_tools import tools
catalog={entry["name"]:entry for entry in tools.list()}
assert set(catalog)=={"read","search","glob"}
assert "next_line" in catalog["read"]["output_schema"]["properties"]
for name in ("read","search","glob"):
    assert "cursor" in catalog[name]["parameters"]["properties"]
    assert "next_cursor" in catalog[name]["output_schema"]["properties"]
read=tools.call("read",{"path":"main.go","start_line":2,"end_line":2})
assert read["text"]=="2: var target = 1\n" and read["next_line"] is None
found=tools.call("search",{"pattern":"target","glob":"**/*.go"})
assert found["matches"]==[{"path":"main.go","line":2,"text":"var target = 1"}]
assert tools.call("glob",{"pattern":"**/*.go"})=={"paths":["main.go"],"truncated":False,"next_cursor":None}
first=tools.call("read",{"path":"pages.txt"})
assert first["end_line"]==2000 and first["next_cursor"] is not None
last=tools.call("read",{"path":"pages.txt","cursor":first["next_cursor"]})
assert last["text"]=="2001: x\n" and last["next_cursor"] is None
first=tools.call("search",{"pattern":"hit","path":"two.txt","limit":1})
assert first["matches"]==[{"path":"two.txt","line":1,"text":"hit"}]
last=tools.call("search",{"pattern":"hit","path":"two.txt","limit":1,"cursor":first["next_cursor"]})
assert last["matches"]==[{"path":"two.txt","line":2,"text":"hit"}] and last["next_cursor"] is None
first=tools.call("glob",{"pattern":"*.txt","limit":1})
assert first["paths"]==["pages.txt"] and first["next_cursor"] is not None
last=tools.call("glob",{"pattern":"*.txt","limit":1,"cursor":first["next_cursor"]})
assert last["paths"]==["two.txt"] and last["next_cursor"] is None
print("passed")`
	input, _ := json.Marshal(map[string]any{"code": source})
	data, err := e.CodeTool().Execute(tool.Context{Context: ctx, Files: files}, input)
	if err != nil {
		t.Fatalf("data=%v err=%v", data, err)
	}
	var out shell.ShellOutput
	if err := json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Stdout != "passed\n" || out.Stderr != "" || out.ExitCode != 0 {
		t.Fatalf("script output: %+v", out)
	}
}

type exchangeResult struct {
	data json.RawMessage
	err  error
}

func exchangeFixture(t *testing.T, e *Executor) (*wire.Writer, io.Reader, <-chan exchangeResult) {
	t.Helper()
	return exchangeFixtureWithIDs(t, e, nil)
}

func exchangeFixtureWithIDs(t *testing.T, e *Executor, ids wordid.Allocator) (*wire.Writer, io.Reader, <-chan exchangeResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	incoming, send := io.Pipe()
	receive, outgoing := io.Pipe()
	done := make(chan exchangeResult, 1)
	go func() {
		data, err := e.exchange(ctx, tool.Context{Context: ctx, CallID: "outer-calm-blue-otter-1", IDs: ids}, e.registry, incoming, &wire.Writer{W: outgoing})
		_ = outgoing.Close()
		done <- exchangeResult{data.Data, err}
	}()
	t.Cleanup(func() { cancel(); _ = incoming.Close(); _ = send.Close(); _ = outgoing.Close(); _ = receive.Close() })
	return &wire.Writer{W: send}, receive, done
}
func receiveResult(t *testing.T, done <-chan exchangeResult) exchangeResult {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(10 * time.Second):
		t.Fatal("exchange did not finish")
		return exchangeResult{}
	}
}

func TestTransportRejectsMalformedAndReplayedCalls(t *testing.T) {
	for _, test := range []struct {
		name   string
		frames []wire.Frame
	}{
		{"zero ID", []wire.Frame{{Type: "call", Name: "unknown", Arguments: json.RawMessage(`{}`)}}},
		{"replay ID", []wire.Frame{{Type: "call", ID: 1, Name: "unknown", Arguments: json.RawMessage(`{}`)}, {Type: "call", ID: 1, Name: "unknown", Arguments: json.RawMessage(`{}`)}}},
		{"oversized arguments", []wire.Frame{{Type: "call", ID: 1, Name: "unknown", Arguments: json.RawMessage(`{"text":"` + strings.Repeat("x", wire.MaxPayload) + `"}`)}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			e, err := New(Config{Backend: runnerBackend{t}})
			if err != nil {
				t.Fatal(err)
			}
			writer, reader, done := exchangeFixture(t, e)
			drained := make(chan struct{})
			go func() { _, _ = io.Copy(io.Discard, reader); close(drained) }()
			for _, frame := range test.frames {
				_ = writer.Write(frame)
			}
			result := receiveResult(t, done)
			if result.err == nil || result.data != nil {
				t.Fatalf("malformed request passed: %v %v", result.data, result.err)
			}
			<-drained
		})
	}
}

func TestTransportBoundsQueueAndRevokesCallsOnExit(t *testing.T) {
	var active, calls atomic.Int32
	entered := make(chan struct{})
	hold, err := tooltest.New("hold", "hold", func(c tool.Context, _ struct{}) (tool.TextResult, error) {
		if calls.Add(1) > 1 {
			return tool.TextResult{Text: "recovered"}, nil
		}
		active.Add(1)
		defer active.Add(-1)
		close(entered)
		<-c.Done()
		return tool.TextResult{}, c.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Backend: runnerBackend{t}, Tools: []tool.Tool{hold}, MaxConcurrentToolCalls: 1})
	if err != nil {
		t.Fatal(err)
	}
	writer, reader, done := exchangeFixture(t, e)
	if err := writer.Write(wire.Frame{Type: "call", ID: 1, Name: "hold", Arguments: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("tool did not enter")
	}
	for id := uint64(2); id <= 5; id++ {
		if err := writer.Write(wire.Frame{Type: "call", ID: id, Name: "hold", Arguments: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	response, err := wire.Read(reader)
	if err != nil || response.ID != 5 || response.Error == nil || !strings.Contains(response.Error.Message, "capacity") {
		t.Fatalf("queue was not bounded: %+v %v", response, err)
	}
	if active.Load() != 1 {
		t.Fatalf("extra tools ran: %d", active.Load())
	}
	if err := writer.Write(wire.Frame{Type: "exit", Output: &shell.ShellOutput{ExitCode: 0}}); err != nil {
		t.Fatal(err)
	}
	result := receiveResult(t, done)
	if result.err != nil || active.Load() != 0 {
		t.Fatalf("exit did not join calls: %v %v active=%d", result.data, result.err, active.Load())
	}
	// A new invocation can use the permit after cancellation of queued and active work.
	if calls.Load() != 1 {
		t.Fatalf("canceled calls executed: %d", calls.Load())
	}

	writer, reader, done = exchangeFixture(t, e)
	_ = writer.Write(wire.Frame{Type: "call", ID: 1, Name: "hold", Arguments: json.RawMessage(`{}`)})
	response, err = wire.Read(reader)
	if err != nil || response.Error != nil || string(response.Data) != `{"text":"recovered"}` {
		t.Fatalf("permit leaked: %+v %v", response, err)
	}
	_ = writer.Write(wire.Frame{Type: "exit", Output: &shell.ShellOutput{ExitCode: 0}})
	if result := receiveResult(t, done); result.err != nil {
		t.Fatal(result.err)
	}
}

func TestOversizedFrameRejectedBeforePayloadRead(t *testing.T) {
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], wire.MaxFrame+1)
	_, err := wire.Read(strings.NewReader(string(header[:])))
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("oversized frame tried to read payload: %v", err)
	}
}

type testIDs func(context.Context, string) (string, error)

func (f testIDs) Next(ctx context.Context, prefix string) (string, error) { return f(ctx, prefix) }

func TestNestedCallIdentityAllocation(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "allocation failure"
		}
		t.Run(name, func(t *testing.T) {
			const id = "inspect-brave-red-fox-1"
			var calls atomic.Int32
			inspect, err := tooltest.New("inspect", "inspect", func(c tool.Context, _ struct{}) (tool.TextResult, error) {
				calls.Add(1)
				if c.CallID != id || c.IDs == nil {
					t.Errorf("nested identity: %q", c.CallID)
				}
				return tool.TextResult{Text: c.CallID}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			e, err := New(Config{Backend: runnerBackend{t}, Tools: []tool.Tool{inspect}})
			if err != nil {
				t.Fatal(err)
			}
			ids := testIDs(func(ctx context.Context, prefix string) (string, error) {
				if ctx.Err() != nil || prefix != "inspect" {
					t.Errorf("allocation context or prefix: %q %v", prefix, ctx.Err())
				}
				if fail {
					return "", errors.New("authority unavailable")
				}
				return id, nil
			})
			writer, reader, done := exchangeFixtureWithIDs(t, e, ids)
			if err := writer.Write(wire.Frame{Type: "call", ID: 1, Name: "inspect", Arguments: json.RawMessage(`{}`)}); err != nil {
				t.Fatal(err)
			}
			response, err := wire.Read(reader)
			if err != nil || response.ID != 1 {
				t.Fatalf("transport result: %+v %v", response, err)
			}
			if fail {
				if response.Error == nil || response.Error.Message != "authority unavailable" || calls.Load() != 0 {
					t.Fatalf("allocation failure ran tool: %+v calls=%d", response, calls.Load())
				}
			} else if response.Error != nil || string(response.Data) != `{"text":"`+id+`"}` || calls.Load() != 1 {
				t.Fatalf("nested result: %+v calls=%d", response, calls.Load())
			}
			if err := writer.Write(wire.Frame{Type: "exit", Output: &shell.ShellOutput{ExitCode: 0}}); err != nil {
				t.Fatal(err)
			}
			if result := receiveResult(t, done); result.err != nil {
				t.Fatal(result.err)
			}
		})
	}
}

type contentFixture struct{ text string }

func (contentFixture) Definition() tool.Definition {
	return tool.Definition{Name: "content", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}
}
func (t contentFixture) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	return tool.Result{Data: json.RawMessage(`{"value":7}`), Content: []model.ContentPart{{Text: t.text}}}, nil
}
func TestContentSizeLimitIsRecoverableInsideBridge(t *testing.T) {
	backend := backendFunc(func(context.Context, string) (Process, error) {
		return newPipeProcess(t, func(input io.ReadCloser, output io.Writer) error {
			if _, err := wire.Read(input); err != nil {
				return err
			}
			writer := &wire.Writer{W: output}
			for i, name := range []string{"large", "small"} {
				if err := writer.Write(wire.Frame{Type: "call", ID: uint64(i + 1), Name: name, Arguments: json.RawMessage(`{}`)}); err != nil {
					return err
				}
				result, err := wire.Read(input)
				if err != nil {
					return err
				}
				if name == "large" {
					if result.Error == nil || !strings.Contains(result.Error.Message, "exceeds") {
						return fmt.Errorf("oversized content did not return a recoverable error: error=%v content_parts=%d", result.Error, len(result.Content))
					}
				} else if result.Error != nil || len(result.Content) != 1 || result.Content[0].Text != "small" || string(result.Data) != `{"value":7}` {
					return errors.New("subsequent call or content lost")
				}
			}
			return writer.Write(wire.Frame{Type: "exit", Output: &shell.ShellOutput{ExitCode: 0}})
		}), nil
	})
	large, _ := tool.Rebind(renameContent("large"), contentFixture{text: strings.Repeat("x", wire.MaxPayload+1)})
	small, _ := tool.Rebind(renameContent("small"), contentFixture{text: "small"})
	executor, err := New(Config{Backend: backend, Tools: []tool.Tool{large, small}})
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	if _, err = executor.CodeTool().Execute(tool.Context{Context: t.Context(), Files: files}, json.RawMessage(`{"code":"script"}`)); err != nil {
		t.Fatal(err)
	}
}

type renameContent string

func (t renameContent) Definition() tool.Definition {
	d := contentFixture{}.Definition()
	d.Name = string(t)
	return d
}
func (renameContent) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	return tool.Result{}, errors.New("unbound fixture")
}

type imageEmitFixture struct {
	im      model.Image
	padding int
}

func (imageEmitFixture) Definition() tool.Definition {
	return tool.Definition{Name: "picture", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}
}
func (f imageEmitFixture) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	return tool.Result{Data: json.RawMessage(`{}`), Content: []model.ContentPart{{Image: f.im}, {Text: strings.Repeat("x", f.padding)}}}, nil
}
func TestPythonExplicitImageEmission(t *testing.T) {
	pythonAvailable(t)
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	im, err := model.NewImage("image/png", b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name           string
		emit           bool
		limit, padding int
	}{{"intermediate hidden", false, 0, 0}, {"explicit emitted", true, 0, 0}, {"above old frame", true, 11 << 20, 9 << 20}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			e, err := New(Config{Backend: runnerBackend{t}, Tools: []tool.Tool{imageEmitFixture{im, tc.padding}}, MaxPayloadBytes: tc.limit})
			if err != nil {
				t.Fatal(err)
			}
			files, err := workspace.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer files.Close()
			source := "from zenloop_tools import tools, ToolError\nimport sys\nr = tools.call_result('picture', {})\nprint('stdout retained')\nprint('stderr retained', file=sys.stderr)\n"
			if tc.emit {
				source += "bad = dict(r['content'][0]); bad['text'] = 'invalid union'\ntry:\n tools.emit_image(bad)\nexcept ToolError:\n print('recovered malformed image')\nelse:\n raise RuntimeError('invalid emission accepted')\ntools.emit_image(r['content'][0])\n"
			}
			args, _ := json.Marshal(map[string]string{"code": source})
			result, err := e.CodeTool().Execute(tool.Context{Context: ctx, Files: files}, args)
			if err != nil {
				t.Fatal(err)
			}
			var output struct{ Stdout, Stderr string }
			if err = json.Unmarshal(result.Data, &output); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.Stdout, "stdout retained") || !strings.Contains(output.Stderr, "stderr retained") {
				t.Fatalf("output lost: %s", result.Data)
			}
			images := 0
			for _, p := range result.Content {
				if !p.Image.Empty() {
					images++
					if !bytes.Equal(p.Image.Bytes(), im.Bytes()) {
						t.Fatal("image changed")
					}
				}
			}
			if images != map[bool]int{false: 0, true: 1}[tc.emit] {
				t.Fatalf("unexpected image count %d", images)
			}
			text := model.NewToolResult(model.ToolResultInput{Data: result.Data, Content: result.Content}).Envelope()
			if !strings.Contains(text, "stdout retained") || !strings.Contains(text, "stderr retained") || strings.Contains(text, "iVBOR") {
				t.Fatalf("incorrect text projection: %s", text)
			}
		})
	}
}

func TestSandboxRejectsInvalidPayloadLimits(t *testing.T) {
	for _, n := range []int{-1, int(^uint(0) >> 1)} {
		if _, err := New(Config{Backend: runnerBackend{t}, MaxPayloadBytes: n}); err == nil {
			t.Fatalf("accepted invalid limit %d", n)
		}
	}
}
