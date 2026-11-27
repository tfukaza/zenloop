package toolworker

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"google.golang.org/grpc/metadata"
)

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
