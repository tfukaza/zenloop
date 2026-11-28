package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool/tooltest"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/runner"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/wire"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

type admissionKey struct{}

// runnerBackend exercises the public executor path without providing isolation.
// It is only used by tests with controlled scripts.
type runnerBackend struct{ t *testing.T }

func (b runnerBackend) Start(ctx context.Context, _ string) (Process, error) {
	p := newPipeProcess(b.t, func(input io.ReadCloser, output io.Writer) error { return runner.Run(ctx, input, output, false) })
	if admitted, _ := ctx.Value(admissionKey{}).(chan struct{}); admitted != nil {
		p.output = &frameObserver{ReadCloser: p.output, admitted: admitted}
	}
	return p, nil
}

func localRun(t *testing.T, ctx context.Context, e *Executor, source string) (builtin.ShellOutput, error) {
	return localRunObserved(t, ctx, e, source, nil)
}
func localRunObserved(t *testing.T, ctx context.Context, e *Executor, source string, admitted chan struct{}) (builtin.ShellOutput, error) {
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		return builtin.ShellOutput{}, err
	}
	defer files.Close()
	if admitted != nil {
		ctx = context.WithValue(ctx, admissionKey{}, admitted)
	}
	args, _ := json.Marshal(map[string]string{"code": source})
	data, err := e.CodeTool().Execute(tool.Context{Context: ctx, CallID: "outer", Agent: &agentctx.Agent{ID: "agent", Session: &agentctx.Session{ID: "session"}}, Files: files}, args)
	var output builtin.ShellOutput
	if len(data.Data) > 0 {
		if decodeErr := json.Unmarshal(data.Data, &output); decodeErr != nil {
			return output, decodeErr
		}
	}
	return output, err
}

func pythonAvailable(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("Python 3 is required")
	}
}

func TestPythonStructuredCallsAndPartialFailure(t *testing.T) {
	pythonAvailable(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	precision := json.RawMessage(`{"integer":9007199254740993,"decimal":1.2300e+09,"empty":{},"nullable":null}`)
	var calls atomic.Int32
	dataTool := tooltest.Fixture{Spec: tool.Definition{Name: "data", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"integer": map[string]any{"type": "integer"}}}}, Fn: func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		calls.Add(1)
		if c.CallID == "outer" || c.Work != nil || c.Agent.ID != "agent" {
			return nil, errors.New("invalid child context")
		}
		return precision, nil
	}}
	partial := tooltest.Fixture{Spec: tool.Definition{Name: "partial", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		return tool.Text("retained"), errors.New("controlled failure")
	}}
	e, err := New(Config{Backend: runnerBackend{t}, Tools: []tool.Tool{dataTool, partial}})
	if err != nil {
		t.Fatal(err)
	}
	output, err := localRun(t, ctx, e, `
import json
from zenloop_tools import tools, ToolError
catalog={tool["name"]:tool for tool in tools.list()}
assert catalog["data"]["output_schema"]["properties"]["integer"]["type"] == "integer"
value=tools.call("data",{})
assert isinstance(value,dict) and value["integer"] == 9007199254740993
assert isinstance(value["empty"],dict) and value["nullable"] is None
try:
    tools.call("partial",{})
except ToolError as error:
    assert str(error)=="controlled failure" and error.data=={"text":"retained"}
else:
    raise AssertionError("failure was not raised")
try:
    tools.call("excluded",{})
except ToolError:
    pass
else:
    raise AssertionError("excluded tool was callable")
print("passed")
`)
	if err != nil || output.Stdout != "passed\n" || output.Stderr != "" {
		t.Fatalf("output=%+v err=%v", output, err)
	}
	if calls.Load() != 1 {
		t.Fatal("unexpected tool executions")
	}
	registry, err := tool.NewRegistry([]tool.Tool{e.CodeTool()})
	if err != nil {
		t.Fatal(err)
	}
	definitions, err := registry.ResolveDefinitions(tool.DescriptionContext{Context: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(definitions[0].Description(), `"output_schema"`) || strings.Contains(definitions[0].Description(), `"parameters"`) {
		t.Fatal("bridge description leaks tool schemas")
	}
}

func TestPythonParallelCallsCorrelateOutOfOrder(t *testing.T) {
	pythonAvailable(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	second := make(chan struct{})
	type input struct {
		ID int `json:"id"`
	}
	type output struct {
		ID int `json:"id"`
	}
	lookup, err := tooltest.New("lookup", "lookup", func(c tool.Context, in input) (output, error) {
		if in.ID == 1 {
			select {
			case <-second:
			case <-c.Done():
				return output{}, c.Err()
			}
		}
		return output{ID: in.ID}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	release, err := tooltest.New("release", "release first call", func(tool.Context, struct{}) (tool.TextResult, error) {
		close(second)
		return tool.TextResult{Text: "released"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Backend: runnerBackend{t}, Tools: []tool.Tool{lookup, release}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := localRun(t, ctx, e, `
from concurrent.futures import ThreadPoolExecutor
from zenloop_tools import tools
with ThreadPoolExecutor(max_workers=2) as pool:
    first=pool.submit(tools.call,"lookup",{"id":1})
    second=pool.submit(tools.call,"lookup",{"id":2})
    assert second.result()=={"id":2}
    tools.call("release",{})
    assert first.result()=={"id":1}
print("parallel")
`)
	if err != nil || result.Stdout != "parallel\n" {
		t.Fatalf("%+v %v", result, err)
	}
}

func TestBridgeConcurrencySharedAndCancellation(t *testing.T) {
	pythonAvailable(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	var active, maximum atomic.Int32
	hold, err := tooltest.New("hold", "hold", func(c tool.Context, _ struct{}) (tool.TextResult, error) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := maximum.Load(); n > old && !maximum.CompareAndSwap(old, n); old = maximum.Load() {
		}
		entered <- struct{}{}
		select {
		case <-release:
			return tool.TextResult{Text: "done"}, nil
		case <-c.Done():
			return tool.TextResult{}, c.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Backend: runnerBackend{t}, Tools: []tool.Tool{hold}, MaxConcurrentToolCalls: 1})
	if err != nil {
		t.Fatal(err)
	}
	source := `from zenloop_tools import tools; print(tools.call("hold",{})["text"])`
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	admissions := []chan struct{}{make(chan struct{}), make(chan struct{})}
	for i := range 2 {
		admitted := admissions[i]
		wg.Go(func() {
			out, err := localRunObserved(t, ctx, e, source, admitted)
			if err == nil && out.Stdout != "done\n" {
				err = errors.New(out.Stderr)
			}
			errs <- err
		})
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for _, admitted := range admissions {
		select {
		case <-admitted:
		case <-ctx.Done():
			t.Fatal("requests were not admitted")
		}
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if maximum.Load() != 1 {
		t.Fatalf("max=%d", maximum.Load())
	}
	ready := make(chan struct{})
	blocking, err := tooltest.New("block", "block until canceled", func(c tool.Context, _ struct{}) (tool.TextResult, error) {
		close(ready)
		<-c.Done()
		return tool.TextResult{}, c.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	blockingExecutor, err := New(Config{Backend: runnerBackend{t}, Tools: []tool.Tool{blocking}})
	if err != nil {
		t.Fatal(err)
	}
	waiting, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		_, err := localRun(t, waiting, blockingExecutor, `from zenloop_tools import tools; tools.call("block",{})`)
		done <- err
	}()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("script did not call blocking tool")
	}
	stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation lost: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("cancellation did not finish")
	}

}

func TestSandboxRejectsUnsafeConfiguration(t *testing.T) {
	shell := builtin.Shell{}
	for _, cfg := range []Config{{}, {Backend: runnerBackend{t}, MaxConcurrentToolCalls: -1}, {Backend: runnerBackend{t}, Tools: []tool.Tool{shell}}} {
		if _, err := New(cfg); err == nil {
			t.Fatalf("accepted %+v", cfg)
		}
	}
}

// The next frame header is requested only after the preceding call was admitted.
type frameObserver struct {
	io.ReadCloser
	reads    int
	admitted chan struct{}
}

func (r *frameObserver) Read(p []byte) (int, error) {
	r.reads++
	if r.reads == 3 {
		close(r.admitted)
	}
	return r.ReadCloser.Read(p)
}

func TestOutputAndHostResultLimitsDrainAndRecover(t *testing.T) {
	pythonAvailable(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	large := tooltest.Fixture{Spec: tool.Definition{Name: "large", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema()}, Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		return tool.Text(strings.Repeat("x", wire.MaxPayload)), nil
	}}
	small, err := tooltest.New("small", "small", func(tool.Context, struct{}) (tool.TextResult, error) { return tool.TextResult{Text: "ok"}, nil })
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Backend: runnerBackend{t}, Tools: []tool.Tool{large, small}})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ name, write, prefix string }{
		{"text", `print("x"*70000,end="")`, "x"},
		{"binary", `os.write(1,b"\xffa"*40000)`, "\uFFFDa"},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := `import sys, os
from zenloop_tools import tools, ToolError
` + test.write + `
print("drained",file=sys.stderr)
try:
    tools.call("large",{})
except ToolError as error:
    assert error.data is None and "limit" in str(error)
else:
    raise AssertionError("oversized host result passed")
assert tools.call("small",{})=={"text":"ok"}
print("recovered",file=sys.stderr)
`
			out, err := localRun(t, ctx, e, script)
			if err != nil || len(out.Stdout) > wire.MaxOutput || !out.StdoutTruncated || out.Stdout != strings.Repeat(test.prefix, (64<<10)/len(test.prefix)) || out.Stderr != "drained\nrecovered\n" {
				t.Fatalf("output limit failed: bytes=%d truncated=%v stderr=%q err=%v", len(out.Stdout), out.StdoutTruncated, out.Stderr, err)
			}
		})
	}
}
