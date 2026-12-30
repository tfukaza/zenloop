package toolworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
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
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"github.com/tfukaza/zenloop/sdk/work"
	"github.com/tfukaza/zenloop/sdk/workspace"
	"google.golang.org/grpc/metadata"
)

func TestRemotePlacementAndContext(t *testing.T) {
	var local, remote atomic.Int32
	worker := echoTool(func(c tool.Context, b json.RawMessage) (json.RawMessage, error) {
		remote.Add(1)
		if c.Agent != nil || c.Work != nil || c.Clients() != nil || c.Files == nil || c.IDs == nil || c.CallID == "" {
			t.Error("host capabilities or missing worker context")
		}
		if _, ok := c.Deadline(); !ok {
			t.Error("missing deadline")
		}
		return b, nil
	})
	endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
	localTool := echoTool(func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		local.Add(1)
		return tool.Text("wrong"), nil
	})
	c := dial(t, endpoint, p.client, []tool.Tool{localTool})
	data, err := invoke(t, c, `{"text":"hello"}`)
	if err != nil || string(data) != `{"text":"hello"}` || local.Load() != 0 || remote.Load() != 1 {
		t.Fatalf("data=%v error=%v local=%d remote=%d", data, err, local.Load(), remote.Load())
	}
}

func TestPartialResultsAndHostMetadata(t *testing.T) {
	workerTool := echoTool(func(_ tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		return tool.Text("partial"), fmt.Errorf("tool-specific failure")
	})
	endpoint, p := fixture(t, []tool.Tool{workerTool}, Limits{})
	local := workerTool.(testTool)
	var described atomic.Int32
	local.spec.DescriptionCallback = func(tool.DescriptionContext) (string, error) {
		described.Add(1)
		return "dynamic host description", nil
	}
	configured, err := tool.WithExecution(local, tool.ExecutionOptions{Mode: tool.ModelChoice})
	if err != nil {
		t.Fatal(err)
	}
	c := dial(t, endpoint, p.client, []tool.Tool{configured})
	registry, err := tool.NewRegistry(c.Tools())
	if err != nil {
		t.Fatal(err)
	}
	definitions, err := registry.ResolveDefinitions(tool.DescriptionContext{Context: t.Context()})
	if err != nil || len(definitions) != 1 || described.Load() != 1 {
		t.Fatalf("description callback: %v", err)
	}
	prepared, err := registry.PrepareCall(model.NewToolCall(model.ToolCallInput{Name: "echo", Arguments: json.RawMessage(`{"text":"value","background":true}`)}))
	if err != nil || !prepared.Background || bytes.Contains(prepared.Arguments, []byte("background")) {
		t.Fatalf("host scheduling lost: %+v %v", prepared, err)
	}
	data, err := prepared.Tool.Execute(tool.Context{Context: t.Context()}, prepared.Arguments)
	var toolErr *ToolError
	if string(data.Data) != `{"text":"partial"}` || !errors.As(err, &toolErr) || toolErr.Message != "tool-specific failure" {
		t.Fatalf("partial=%v err=%v", data, err)
	}
}

func TestBuiltinToolsHaveDirectAndRemoteParity(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("Bash unavailable")
	}
	tools := []tool.Tool{filetools.ReadFile{}, filetools.WriteFile{}, shell.Shell{}}
	endpoint, p := fixture(t, tools, Limits{})
	c := dial(t, endpoint, p.client, tools)
	directFiles, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer directFiles.Close()
	direct, err := tool.NewRegistry(tools)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := tool.NewRegistry(c.Tools())
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ name, args string }{
		{"write", `{"path":"note.txt","content":"head\\n"}`},
		{"bash", `{"command":"printf tail >> note.txt; printf shell-output"}`},
		{"read", `{"path":"note.txt"}`},
	} {
		call := model.NewToolCall(model.ToolCallInput{Name: step.name, Arguments: json.RawMessage(step.args)})
		a, err := direct.Invoke(tool.Context{Context: t.Context(), Files: directFiles}, call)
		if err != nil {
			t.Fatal(err)
		}
		b, err := remote.Invoke(tool.Context{Context: t.Context()}, call)
		if err != nil {
			t.Fatal(err)
		}
		var left, right any
		if err := json.Unmarshal(a.Data, &left); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b.Data, &right); err != nil {
			t.Fatal(err)
		}
		canonicalA, _ := json.Marshal(left)
		canonicalB, _ := json.Marshal(right)
		if !bytes.Equal(canonicalA, canonicalB) {
			t.Fatalf("%v direct=%v remote=%v", step.name, a, b)
		}
	}
}

type scriptedWorkerModel func(context.Context, model.Request) (model.Response, error)

func (scriptedWorkerModel) ModelID() string { return "worker-background-test" }

func (f scriptedWorkerModel) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	return f(ctx, r)
}

func TestSDKRemoteModelChoiceBackgroundAndDescriptions(t *testing.T) {
	entered, release, launched := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var remoteCalls, localCalls, descriptions, modelCalls atomic.Int32
	workerTool := echoTool(func(c tool.Context, args json.RawMessage) (json.RawMessage, error) {
		remoteCalls.Add(1)
		var fields map[string]any
		if err := json.Unmarshal(args, &fields); err != nil {
			return nil, err
		}
		if len(fields) != 1 || fields["text"] != "work" {
			return nil, fmt.Errorf("scheduling arguments crossed worker boundary: %s", args)
		}
		if c.Work != nil || c.Agent != nil {
			return nil, fmt.Errorf("host runtime crossed worker boundary")
		}
		close(entered)
		select {
		case <-release:
			return tool.Text("result-from-worker"), nil
		case <-c.Done():
			return nil, c.Err()
		}
	}).(testTool)
	workerTool.spec.DescriptionCallback = func(tool.DescriptionContext) (string, error) {
		return "", fmt.Errorf("worker description callback must not run")
	}
	local := echoTool(func(tool.Context, json.RawMessage) (json.RawMessage, error) {
		localCalls.Add(1)
		return nil, fmt.Errorf("local implementation ran")
	}).(testTool)
	local.spec.DescriptionCallback = func(c tool.DescriptionContext) (string, error) {
		if c.Agent == nil {
			return "", fmt.Errorf("missing host agent description context")
		}
		descriptions.Add(1)
		return "Application-owned dynamic guidance", nil
	}
	scheduled, err := tool.WithExecution(local, tool.ExecutionOptions{Mode: tool.ModelChoice, Lifetime: work.TaskLifetime, ModelChoosesLifetime: true})
	if err != nil {
		t.Fatal(err)
	}
	endpoint, pki := fixture(t, []tool.Tool{workerTool}, Limits{})
	client := dial(t, endpoint, pki.client, []tool.Tool{scheduled})
	scripted := scriptedWorkerModel(func(ctx context.Context, r model.Request) (model.Response, error) {
		if r.Tools().Len() != 1 || !strings.Contains(r.Tools().At(0).Description(), "Application-owned dynamic guidance") ||
			!strings.Contains(r.Tools().At(0).Description(), "Lifetime defaults to 'task'") ||
			!strings.Contains(r.Tools().At(0).Parameters().String(), `"lifetime"`) {
			return model.Response{}, fmt.Errorf("dynamic host guidance lost")
		}
		switch modelCalls.Add(1) {
		case 1:
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "launch", Name: "echo", Arguments: json.RawMessage(`{"text":"work","background":true,"lifetime":"session"}`)})}}), StopReason: model.ToolCalls}, nil
		case 2:
			select {
			case <-entered:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
			found := false
			for _, message := range r.Messages().All() {
				for _, result := range message.ToolResults().All() {
					if result.HasWork() && result.Work().Kind == work.ToolKind && result.Work().Status == work.Running {
						found = true
					}
				}
			}
			if !found {
				return model.Response{}, fmt.Errorf("SDK did not return running background handle")
			}
			close(launched)
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "launched"}), StopReason: model.Complete}, nil
		case 3:
			found := false
			for _, message := range r.Messages().All() {
				if strings.Contains(message.Text(), "<background-result") && strings.Contains(message.Text(), "result-from-worker") {
					found = true
				}
			}
			if !found {
				return model.Response{}, fmt.Errorf("remote completion not delivered to model")
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
		default:
			return model.Response{}, fmt.Errorf("unexpected extra model request")
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	session, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: scripted}, Tools: client.Tools()}, sdk.SessionConfig{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := session.Close(cleanup); err != nil {
			t.Error(err)
		}
	})
	if err := session.Start("Run remotely in the background"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-launched:
	case <-ctx.Done():
		t.Fatal("SDK never received background handle", ctx.Err())
	}
	close(release)
	result, err := session.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "done" || modelCalls.Load() != 3 || descriptions.Load() != 3 || remoteCalls.Load() != 1 || localCalls.Load() != 0 {
		t.Fatalf("result=%q models=%d descriptions=%d remote=%d local=%d", result.Text, modelCalls.Load(), descriptions.Load(), remoteCalls.Load(), localCalls.Load())
	}
}

type workerTraceRecorder struct {
	tracing.ProcessorBase
	mu   sync.Mutex
	ends []tracing.SpanSnapshot
}

func (r *workerTraceRecorder) OnSpanEnd(_ context.Context, s tracing.SpanSnapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ends = append(r.ends, s)
}

func TestNativeTraceparentCrossesWorkerWithoutHostMetadata(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	records := new(workerTraceRecorder)
	provider, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{records}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := provider.Shutdown(cleanup); err != nil {
			t.Error(err)
		}
	})
	type contextKey struct{}
	type observed struct {
		identity tracing.SpanContext
		parent   string
		bad      bool
	}
	seen := make(chan observed, 1)
	implementation := echoTool(func(c tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		parents := metadata.ValueFromIncomingContext(c.Context, "traceparent")
		value := observed{identity: tracing.Context(c.Context), bad: len(parents) != 1 || c.Agent != nil || c.Work != nil || c.Value(contextKey{}) != nil}
		if len(parents) == 1 {
			value.parent = parents[0]
		}
		for _, key := range []string{"authorization", "cookie", "baggage", "tracestate", "private-marker"} {
			if len(metadata.ValueFromIncomingContext(c.Context, key)) != 0 {
				value.bad = true
			}
		}
		seen <- value
		return tool.Text("worker-result"), nil
	})
	pki := certificates(t)
	server, err := NewServer(ServerConfig{Tracing: provider, TLS: pki.server, AllowedClients: []string{"spiffe://zenloop.test/app"}, Workspace: t.TempDir(), Tools: []tool.Tool{implementation}})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, stopServer := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(serveCtx, listener) }()
	t.Cleanup(func() {
		stopServer()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("worker failed to stop")
		}
	})
	client, err := Dial(ctx, ClientConfig{Tracing: provider, Endpoint: listener.Addr().String(), TLS: pki.client, Tools: []tool.Tool{implementation}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := client.Close(cleanup); err != nil {
			t.Error(err)
		}
	})
	outer, span := provider.StartSpan(context.WithValue(ctx, contextKey{}, "host-private"), tracing.Operation{Name: "host-tool", Kind: "tool"})
	host := tracing.Context(outer)
	outer = metadata.NewOutgoingContext(outer, metadata.Pairs("authorization", "host-secret", "cookie", "host-secret", "baggage", "host-secret", "tracestate", "host-secret", "private-marker", "host-secret"))
	if _, err := client.Tools()[0].Execute(tool.Context{Context: outer}, json.RawMessage(`{"text":"work"}`)); err != nil {
		t.Fatal(err)
	}
	span.End(tracing.Result{Outcome: "success"})
	var got observed
	select {
	case got = <-seen:
	case <-ctx.Done():
		t.Fatal("worker handler did not report context")
	}
	if got.bad {
		t.Fatal("worker received host metadata or runtime context")
	}
	if got.identity.TraceID != host.TraceID || got.identity.SpanID == "" || got.identity.SpanID == host.SpanID {
		t.Fatalf("worker context is not a distinct descendant: %+v", got.identity)
	}
	records.mu.Lock()
	defer records.mu.Unlock()
	var rpc, execution tracing.SpanSnapshot
	for _, s := range records.ends {
		switch s.Kind {
		case "worker_rpc":
			rpc = s
		case "worker_execution":
			execution = s
		}
	}
	if rpc.Context.SpanID == "" || execution.Context.SpanID == "" {
		t.Fatalf("missing worker spans: %v", records.ends)
	}
	if rpc.Parent != host || execution.Parent != rpc.Context || execution.Context != got.identity {
		t.Fatalf("worker ancestry host=%+v rpc=%+v execution=%+v", host, rpc, execution)
	}
	if want := "00-" + rpc.Context.TraceID + "-" + rpc.Context.SpanID + "-01"; got.parent != want {
		t.Errorf("wire traceparent=%q want %q", got.parent, want)
	}
}
