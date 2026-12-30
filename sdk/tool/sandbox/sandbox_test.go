package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/runner"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/wire"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

type admissionKey struct{}

func TestRunnerRejectsOtherProtocolVersions(t *testing.T) {
	for _, version := range []int{0, 3} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		var frames bytes.Buffer
		writer := wire.Writer{W: &frames}
		if err := writer.Write(wire.Frame{Type: "start", Protocol: version, MaxPayloadBytes: wire.MaxPayload, Mode: "shell", Source: "true"}); err != nil {
			cancel()
			t.Fatal(err)
		}
		var output bytes.Buffer
		err := runner.Run(ctx, io.NopCloser(&frames), &output, false)
		cancel()
		if err == nil || err.Error() != "invalid execution request" || output.Len() != 0 {
			t.Fatalf("protocol %d: output %q, error %v", version, output.String(), err)
		}
	}
}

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

func localRun(t *testing.T, ctx context.Context, e *Executor, source string) (shell.ShellOutput, error) {
	return localRunObserved(t, ctx, e, source, nil)
}
func localRunObserved(t *testing.T, ctx context.Context, e *Executor, source string, admitted chan struct{}) (shell.ShellOutput, error) {
	files, err := workspace.Open(t.TempDir())
	if err != nil {
		return shell.ShellOutput{}, err
	}
	defer files.Close()
	if admitted != nil {
		ctx = context.WithValue(ctx, admissionKey{}, admitted)
	}
	args, _ := json.Marshal(map[string]string{"code": source})
	data, err := e.CodeTool().Execute(tool.Context{Context: ctx, CallID: "outer", Agent: &agentctx.Agent{ID: "agent", Session: &agentctx.Session{ID: "session"}}, Files: files}, args)
	var output shell.ShellOutput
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
	shell := shell.Shell{}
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

type scriptedModel func(context.Context, model.Request) (model.Response, error)

func (scriptedModel) ModelID() string { return "test" }

func (m scriptedModel) Generate(c context.Context, r model.Request) (model.Response, error) {
	return m(c, r)
}

func TestAgentDiscoversToolAndReceivesStructuredResult(t *testing.T) {
	pythonAvailable(t)
	type output struct {
		Value int64 `json:"value"`
	}
	lookup, err := tooltest.New("lookup", "lookup", func(tool.Context, struct{}) (output, error) { return output{9007199254740993}, nil })
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Backend: runnerBackend{t}, Tools: []tool.Tool{lookup}})
	if err != nil {
		t.Fatal(err)
	}
	step := 0
	fake := scriptedModel(func(_ context.Context, r model.Request) (model.Response, error) {
		step++
		if step == 1 {
			var guidance string
			for _, definition := range r.Tools().All() {
				if definition.Name() == "execute_code" {
					guidance = definition.Description()
				}
			}
			if !strings.Contains(guidance, `"name":"lookup"`) || strings.Contains(guidance, `"properties":{"value":`) || strings.Contains(r.SystemPrompt(), "lookup") {
				return model.Response{}, fmt.Errorf("tool metadata missing or hidden schema leaked into request")
			}
			args, _ := json.Marshal(map[string]string{"code": `from zenloop_tools import tools; print(tools.call("lookup",{})["value"])`})
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "code", Name: "execute_code", Arguments: args})}}), StopReason: model.ToolCalls}, nil
		}
		if step != 2 {
			return model.Response{}, fmt.Errorf("unexpected model call")
		}
		if r.Messages().Len() != 3 || r.Messages().At(2).ToolResults().Len() != 1 {
			return model.Response{}, fmt.Errorf("unexpected history")
		}
		result := r.Messages().At(2).ToolResults().At(0)
		var out shell.ShellOutput
		if result.HasError() || result.Data().Decode(&out) != nil || out.Stdout != "9007199254740993\n" || out.ExitCode != 0 {
			return model.Response{}, fmt.Errorf("incorrect structured result: %+v", result)
		}
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	session, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: fake, MaxConcurrentTools: 1}, Tools: []tool.Tool{e.CodeTool()}}, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.WithoutCancel(ctx))
	err = session.Start("lookup")
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.Wait(ctx)
	if err != nil || result.Text != "done" || step != 2 {
		t.Fatalf("%+v %v calls=%d", result, err, step)
	}
}

func TestAgentBridgeUsesPolicyAndHooksWithoutNativeLoading(t *testing.T) {
	for _, restriction := range []string{"policy", "selection", "ceiling", "unregistered"} {
		t.Run(restriction, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var lookupCalls, blockedCalls, codeOnlyCalls atomic.Int32
			spec := func(name string) tool.Definition {
				return tool.Definition{Name: name, Description: name + " short summary",
					Parameters:   map[string]any{"type": "object", "properties": map[string]any{"hidden_input_marker": map[string]any{"type": "string"}}, "additionalProperties": false},
					OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"hidden_output_marker": map[string]any{"type": "string"}}, "required": []string{"hidden_output_marker"}}}
			}
			var lookup tool.Tool = tooltest.Fixture{Spec: spec("lookup"), Fn: func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
				lookupCalls.Add(1)
				if strings.Contains(string(args), "timeout") {
					<-c.Done()
					return nil, c.Err()
				}
				if strings.Contains(string(args), "badoutput") {
					return json.RawMessage(`{"hidden_output_marker":123}`), nil
				}
				if c.CallID == "" || c.Agent == nil {
					return nil, fmt.Errorf("missing child identity")
				}
				return json.RawMessage(`{"hidden_output_marker":"lookup"}`), nil
			}}
			lookup, err := tool.WithExecution(lookup, tool.ExecutionOptions{Timeout: 50 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}

			blocked := tooltest.Fixture{Spec: spec("blocked"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				blockedCalls.Add(1)
				return json.RawMessage(`{"hidden_output_marker":"blocked"}`), nil
			}}
			codeOnly := tooltest.Fixture{Spec: spec("code_only"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
				codeOnlyCalls.Add(1)
				return json.RawMessage(`{"hidden_output_marker":"code_only"}`), nil
			}}
			backend := backendFunc(func(context.Context, string) (Process, error) {
				return newPipeProcess(t, func(input io.ReadCloser, output io.Writer) error {
					start, err := wire.Read(input)
					if err != nil {
						return err
					}
					wantCatalogSize := 2
					if restriction == "unregistered" {
						wantCatalogSize = 1
					}
					if len(start.Catalog) != wantCatalogSize || start.Catalog[0].Name() != "lookup" || (wantCatalogSize == 2 && start.Catalog[1].Name() != "code_only") {
						return fmt.Errorf("wrong permitted catalog: %+v", start.Catalog)
					}
					if !strings.Contains(start.Catalog[0].Parameters().String(), "hidden_input_marker") {
						return fmt.Errorf("runtime lookup schema missing")
					}
					writer := &wire.Writer{W: output}
					calls := []struct {
						name, args string
						rejected   bool
					}{
						{"blocked", `{}`, true},
						{"lookup", `{"hidden_input_marker":123}`, true},
						{"lookup", `{"hidden_input_marker":"reject"}`, true},
						{"lookup", `{"hidden_input_marker":"badoutput"}`, true},
						{"lookup", `{"hidden_input_marker":"timeout"}`, true},
						{"lookup", `{}`, false},
						{"code_only", `{}`, restriction == "unregistered"},
					}
					for i, call := range calls {
						if err := writer.Write(wire.Frame{Type: "call", ID: uint64(i + 1), Name: call.name, Arguments: json.RawMessage(call.args)}); err != nil {
							return err
						}
						result, err := wire.Read(input)
						if err != nil {
							return err
						}
						if (result.Error != nil) != call.rejected {
							return fmt.Errorf("call %v rejected=%v: %+v", call.name, call.rejected, result)
						}
						if !call.rejected && !strings.Contains(string(result.Data), call.name) {
							return fmt.Errorf("wrong nested result %v", result.Data)
						}
					}
					return writer.Write(wire.Frame{Type: "exit", Output: &shell.ShellOutput{Stdout: "bridge passed"}})
				}), nil
			})
			executor, err := New(Config{Backend: backend, Tools: []tool.Tool{lookup, blocked, codeOnly}})
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			before, after := map[string]int{}, map[string]int{}
			taskID, identityError := "", ""
			agent := &sdk.Agent{DeferredTools: []sdk.DeferredTool{{Tool: lookup}, {Tool: blocked}}, Tools: []tool.Tool{executor.CodeTool()},
				Callbacks: sdk.AgentCallbacks{
					BeforeTool: []sdk.BeforeToolCallback{func(c sdk.ToolCallContext) error {
						mu.Lock()
						defer mu.Unlock()
						before[c.ToolName]++
						if c.TaskID == "" || c.CallID == "" {
							identityError = "missing callback identity"
						}
						if taskID == "" {
							taskID = c.TaskID
						} else if taskID != c.TaskID {
							identityError = "child task identity changed"
						}
						if c.ToolName == "lookup" && strings.Contains(string(c.Arguments), "reject") {
							return fmt.Errorf("hook rejected fixture")
						}
						return nil
					}},
					AfterTool: []sdk.AfterToolCallback{func(c sdk.ToolResultContext) {
						mu.Lock()
						defer mu.Unlock()
						after[c.ToolName]++
						wantRejected := c.ToolName == "lookup" && strings.Contains(string(c.Arguments), "reject")
						wantBadOutput := c.ToolName == "lookup" && strings.Contains(string(c.Arguments), "badoutput")
						wantTimeout := c.ToolName == "lookup" && strings.Contains(string(c.Arguments), "timeout")
						if wantTimeout && !errors.Is(c.Err, context.DeadlineExceeded) {
							identityError = "nested deadline not propagated"
						}
						if c.Invoked == wantRejected || (c.Err != nil) != (wantRejected || wantBadOutput || wantTimeout) {
							identityError = "incorrect callback invocation/error state"
						}
					}},
				}}
			config := sdk.SessionConfig{WorkingDir: t.TempDir()}
			switch restriction {
			case "policy":
				agent.Policy.Tools.Deny = []string{"blocked"}
			case "unregistered":
				agent.Policy.Tools.Deny = []string{"blocked", "code_only"}
			case "selection":
				agent.Capabilities.Tools = map[string]bool{"blocked": false}
			case "ceiling":
				config.Policy.Tools.Deny = []string{"blocked"}
			}
			step := 0
			fake := scriptedModel(func(_ context.Context, r model.Request) (model.Response, error) {
				step++
				if strings.Contains(r.SystemPrompt(), "hidden_input_marker") || strings.Contains(r.SystemPrompt(), "hidden_output_marker") {
					return model.Response{}, fmt.Errorf("hidden bridge schemas leaked into prompt")
				}
				for _, d := range r.Tools().All() {
					if d.Name() == "lookup" || d.Name() == "blocked" || d.Name() == "code_only" {
						return model.Response{}, fmt.Errorf("code tools loaded natively")
					}
					if strings.Contains(d.Description(), "hidden_input_marker") || strings.Contains(d.Description(), `"output_schema"`) || strings.Contains(d.Description(), `"name":"blocked"`) {
						return model.Response{}, fmt.Errorf("bridge metadata leaked schema or forbidden tool")
					}
				}
				if step == 1 {
					return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "code", Name: "execute_code", Arguments: json.RawMessage(`{"code":"controlled script"}`)})}})}, nil
				}
				if step != 2 || r.Messages().Len() != 3 {
					return model.Response{}, fmt.Errorf("unexpected request")
				}
				result := r.Messages().At(2).ToolResults().At(0)
				var out shell.ShellOutput
				if result.HasError() || result.Data().Decode(&out) != nil || out.Stdout != "bridge passed" {
					return model.Response{}, fmt.Errorf("incorrect bridge result: %+v", result)
				}
				return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
			})
			agent.Parameters = agentctx.AgentParameters{Model: fake, MaxConcurrentTools: 1}
			session, err := sdk.NewSession(ctx, agent, config)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close(context.WithoutCancel(ctx))
			if err := session.Start("use code tools"); err != nil {
				t.Fatal(err)
			}
			result, err := session.Wait(ctx)
			if err != nil || result.Text != "done" {
				t.Fatalf("%+v %v", result, err)
			}
			wantCodeOnly := int32(1)
			if restriction == "unregistered" {
				wantCodeOnly = 0
			}
			if lookupCalls.Load() != 3 || codeOnlyCalls.Load() != wantCodeOnly || blockedCalls.Load() != 0 {
				t.Fatalf("invocations lookup=%d code_only=%d blocked=%d", lookupCalls.Load(), codeOnlyCalls.Load(), blockedCalls.Load())
			}
			mu.Lock()
			defer mu.Unlock()
			for _, name := range []string{"execute_code", "lookup", "code_only"} {
				want := 1
				if name == "code_only" && restriction == "unregistered" {
					want = 0
				}
				if name == "lookup" {
					want = 4
				}
				if before[name] != want || after[name] != want {
					t.Fatalf("hooks %v before=%d after=%d", name, before[name], after[name])
				}
			}
			if before["blocked"] != 0 || before["lookup"] != 4 || identityError != "" {
				t.Fatalf("invalid hook state: %v %v %v", before, after, identityError)
			}
		})
	}
}

type catalogModel string

func (m catalogModel) ModelID() string { return string(m) }
func (catalogModel) Generate(context.Context, model.Request) (model.Response, error) {
	panic("unexpected generation")
}

func TestSandboxCatalogUsesInvokingModel(t *testing.T) {
	failure := errors.New("catalog failed")
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			starts := 0
			var process *pipeProcess
			e, err := New(Config{Backend: backendFunc(func(context.Context, string) (Process, error) {
				starts++
				process = newPipeProcess(t, func(input io.ReadCloser, output io.Writer) error {
					frame, err := wire.Read(input)
					if err != nil {
						return err
					}
					if len(frame.Catalog) != 1 || frame.Catalog[0].Description() != "current-model" {
						return fmt.Errorf("wrong catalog: %+v", frame.Catalog)
					}
					return (&wire.Writer{W: output}).Write(wire.Frame{Type: "exit", Output: &shell.ShellOutput{Stdout: "ok"}})
				})
				return process, nil
			}), Tools: []tool.Tool{tooltest.Fixture{Spec: tool.Definition{Name: "dynamic", Parameters: map[string]any{"type": "object"}, OutputSchema: tool.TextSchema(), DescriptionCallback: func(c tool.DescriptionContext) (string, error) {
				if fail {
					return "", failure
				}
				return c.Agent.Parameters.Model.ModelID(), nil
			}}}}})
			if err != nil {
				t.Fatal(err)
			}
			files, err := workspace.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = files.Close() })
			c := tool.Context{Context: ctx, Files: files, Agent: &agentctx.Agent{Parameters: agentctx.AgentParameters{Model: catalogModel("current-model")}}}
			if !fail {
				r, err := tool.NewRegistry([]tool.Tool{e.CodeTool()})
				if err != nil {
					t.Fatal(err)
				}
				defs, err := r.ResolveDefinitions(tool.DescriptionContext{Context: c, Agent: c.Agent})
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(defs[0].Description(), `"description":"current-model"`) {
					t.Fatalf("model description: %v", defs[0].Description())
				}
			}
			_, err = e.CodeTool().Execute(c, []byte(`{"code":"pass"}`))
			if fail {
				if !errors.Is(err, failure) || starts != 0 {
					t.Fatalf("failed catalog started backend: %d %v", starts, err)
				}
			} else if err != nil || starts != 1 || process.closed.Load() != 1 {
				t.Fatalf("execution/cleanup: starts=%d err=%v", starts, err)
			}
		})
	}
}

func TestPythonCatalogPreservesSchemaNumbers(t *testing.T) {
	pythonAvailable(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	numbered := tooltest.Fixture{Spec: tool.Definition{Name: "numbered", Description: "Exact numeric schemas", Parameters: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "number", "minimum": json.Number("9007199254740993"), "multipleOf": json.Number("1.2300e+09")}}}, OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer", "maximum": json.Number("9007199254740995")}}}}}
	executor, err := New(Config{Backend: runnerBackend{t: t}, Tools: []tool.Tool{numbered}})
	if err != nil {
		t.Fatal(err)
	}
	output, err := localRun(t, ctx, executor, `
from zenloop_tools import tools
catalog=tools.list()
assert len(catalog)==1
entry=catalog[0]
assert entry["name"]=="numbered"
assert entry["description"]=="Exact numeric schemas"
assert entry["parameters"]["properties"]["n"]["minimum"]==9007199254740993
assert entry["parameters"]["properties"]["n"]["multipleOf"]==1230000000
assert entry["output_schema"]["properties"]["n"]["maximum"]==9007199254740995
print("passed")
`)
	if err != nil || output.Stdout != "passed\n" || output.Stderr != "" {
		t.Fatalf("catalog runner output=%+v error=%v", output, err)
	}
}

func TestExecutionToolsAdvertiseSourceAndOutputSchemas(t *testing.T) {
	executor, err := New(Config{Backend: runnerBackend{t: t}})
	if err != nil {
		t.Fatal(err)
	}
	const wantOutput = `{"additionalProperties":false,"properties":{"exit_code":{"maximum":9223372036854775807,"minimum":-9223372036854775808,"type":"integer"},"stderr":{"type":"string"},"stderr_truncated":{"type":"boolean"},"stdout":{"type":"string"},"stdout_truncated":{"type":"boolean"}},"required":["stdout","stderr","exit_code","stdout_truncated","stderr_truncated"],"type":"object"}`
	for _, tc := range []struct {
		tool        tool.Tool
		name, field string
	}{
		{executor.CodeTool(), "execute_code", "code"},
		{executor.ShellTool(), "bash", "command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			definition := tc.tool.Definition()
			parameters, err := json.Marshal(definition.Parameters)
			if err != nil {
				t.Fatal(err)
			}
			output, err := json.Marshal(definition.OutputSchema)
			if err != nil {
				t.Fatal(err)
			}
			wantParameters := `{"additionalProperties":false,"properties":{"` + tc.field + `":{"maxLength":1048576,"minLength":1,"type":"string"}},"required":["` + tc.field + `"],"type":"object"}`
			if definition.Name != tc.name || string(parameters) != wantParameters || string(output) != wantOutput {
				t.Fatalf("definition %q: parameters %s, output %s", definition.Name, parameters, output)
			}
		})
	}
}

func TestBashSchedulingDescriptionMatchesSchema(t *testing.T) {
	executor, err := New(Config{Backend: runnerBackend{t: t}})
	if err != nil {
		t.Fatal(err)
	}
	configured := executor.ShellTool()
	for _, tc := range []struct {
		mode                 tool.ExecutionMode
		background, lifetime bool
		guidance             string
	}{
		{tool.ModelChoice, true, true, "Set background to true"},
		{tool.BackgroundOnly, false, true, "Returns a work handle immediately"},
		{tool.ForegroundOnly, false, false, "Waits for the result before returning"},
		{tool.ModelChoice, true, true, "Set background to true"},
	} {
		configured, err = tool.WithExecution(configured, tool.ExecutionOptions{Mode: tc.mode, ModelChoosesLifetime: true})
		if err != nil {
			t.Fatal(err)
		}
		registry, err := tool.NewRegistry([]tool.Tool{configured})
		if err != nil {
			t.Fatal(err)
		}
		defs, err := registry.ResolveDefinitions(tool.DescriptionContext{Context: t.Context()})
		if err != nil || len(defs) != 1 {
			t.Fatalf("mode %v: definitions=%v err=%v", tc.mode, defs, err)
		}
		description, schema := defs[0].Description(), defs[0].Parameters().String()
		if !strings.Contains(description, "isolated execution environment") ||
			!strings.Contains(description, tc.guidance) ||
			strings.Contains(description, "Lifetime defaults to 'session'") != tc.lifetime ||
			strings.Contains(description, "Set background to true") != tc.background ||
			strings.Contains(schema, `"lifetime"`) != tc.lifetime ||
			strings.Contains(schema, `"background"`) != tc.background {
			t.Fatalf("mode %v: description=%q schema=%s", tc.mode, description, schema)
		}
	}
}
