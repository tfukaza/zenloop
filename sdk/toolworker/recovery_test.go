package toolworker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/toolworker/internal/wire"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

func TestUncertainMutationIsNotReplayed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mutations")
	var calls atomic.Int32
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) {
		calls.Add(1)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		if _, err := f.WriteString("mutation\n"); err != nil {
			return nil, err
		}
		return b, nil
	})
	p := certificates(t)
	inner, err := NewServer(ServerConfig{TLS: p.server, AllowedClients: []string{"spiffe://zenloop.test/app"}, Workspace: t.TempDir(), Tools: []tool.Tool{worker}})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := adversarialEndpoint(t, p, &lostResponse{ToolWorkerServer: &rpcServer{server: inner}})
	c := dial(t, endpoint, p.client, []tool.Tool{worker})
	_, err = invoke(t, c, `{"text":"mutation"}`)
	var unknown *InvocationError
	if !errors.As(err, &unknown) || !unknown.OutcomeUnknown || unknown.ExecutionID == "" {
		t.Fatalf("missing uncertain outcome: %v", err)
	}
	state, err := c.Execution(t.Context(), unknown.ExecutionID)
	if err != nil || state.State != "succeeded" {
		t.Fatalf("status=%+v %v", state, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "mutation\n" || calls.Load() != 1 {
		t.Fatalf("replayed mutation %v count=%d err=%v", data, calls.Load(), err)
	}
}

type lostResponse struct{ wire.ToolWorkerServer }

func (s *lostResponse) Execute(ctx context.Context, r *wire.ExecuteRequest) (*wire.ExecuteResponse, error) {
	_, err := s.ToolWorkerServer.Execute(ctx, r)
	if err != nil {
		return nil, err
	}
	return nil, status.Error(codes.Unavailable, "response lost after execution")
}

func TestWorkerRestartDoesNotRecreateSession(t *testing.T) {
	var calls atomic.Int32
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { calls.Add(1); return b, nil })
	p := certificates(t)
	config := ServerConfig{TLS: p.server, AllowedClients: []string{"spiffe://zenloop.test/app"}, Workspace: t.TempDir(), Tools: []tool.Tool{worker}}
	first, err := NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, stop := startServer(t, first, "127.0.0.1:0")
	c := dial(t, endpoint, p.client, []tool.Tool{worker})
	if _, err := invoke(t, c, `{"text":"first"}`); err != nil {
		t.Fatal(err)
	}
	stop()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for state := c.conn.GetState(); state == connectivity.Ready; state = c.conn.GetState() {
		if !c.conn.WaitForStateChange(ctx, state) {
			t.Fatal("old worker transport did not disconnect")
		}
	}
	next, err := NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = startServer(t, next, endpoint)
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = c.Close(cleanup)
	})
	if _, err := healthpb.NewHealthClient(c.conn).Check(ctx, &healthpb.HealthCheckRequest{}, grpc.WaitForReady(true)); err != nil {
		t.Fatal(err)
	}
	_, err = invoke(t, c, `{"text":"must not run"}`)
	var executionErr *InvocationError
	if !errors.As(err, &executionErr) || status.Code(executionErr.Err) != codes.NotFound || calls.Load() != 1 {
		t.Fatalf("restart replay count=%d error=%v", calls.Load(), err)
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func forwardingEndpoint(t *testing.T, backend string) (string, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	connections := map[net.Conn]bool{}
	var wg sync.WaitGroup
	drop := func() {
		mu.Lock()
		defer mu.Unlock()
		for c := range connections {
			_ = c.Close()
		}
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			front, err := listener.Accept()
			if err != nil {
				return
			}
			back, err := net.DialTimeout("tcp", backend, time.Second)
			if err != nil {
				_ = front.Close()
				continue
			}
			mu.Lock()
			connections[front] = true
			connections[back] = true
			mu.Unlock()
			wg.Add(2)
			copyConnection := func(dst, src net.Conn) {
				defer wg.Done()
				_, _ = io.Copy(dst, src)
				_ = dst.Close()
				_ = src.Close()
				mu.Lock()
				delete(connections, dst)
				delete(connections, src)
				mu.Unlock()
			}
			go copyConnection(front, back)
			go copyConnection(back, front)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		drop()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("forwarder leaked")
		}
	})
	return listener.Addr().String(), drop
}

func TestTransportDisconnectAfterMutation(t *testing.T) {
	mutated := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseAll()
	path := filepath.Join(t.TempDir(), "effects")
	var effects atomic.Int32
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) {
		effects.Add(1)
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		_, err = f.WriteString("one mutation\n")
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		close(mutated)
		<-release
		return b, nil
	})
	endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
	proxy, drop := forwardingEndpoint(t, endpoint)
	c := dial(t, proxy, p.client, []tool.Tool{worker})
	outcome := make(chan error, 1)
	go func() {
		registry, err := tool.NewRegistry(c.Tools())
		if err != nil {
			outcome <- err
			return
		}
		_, err = registry.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "echo", Arguments: json.RawMessage(`{"text":"mutation"}`)}))
		outcome <- err
	}()
	select {
	case <-mutated:
	case <-time.After(3 * time.Second):
		t.Fatal("mutation never executed")
	}
	drop()
	releaseAll()
	var callErr error
	select {
	case callErr = <-outcome:
	case <-time.After(3 * time.Second):
		t.Fatal("disconnected call never returned")
	}
	var unknown *InvocationError
	if !errors.As(callErr, &unknown) || !unknown.OutcomeUnknown {
		t.Fatalf("disconnect outcome: %v", callErr)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := healthpb.NewHealthClient(c.conn).Check(ctx, &healthpb.HealthCheckRequest{}, grpc.WaitForReady(true)); err != nil {
		t.Fatal(err)
	}
	state, err := c.Execution(ctx, unknown.ExecutionID)
	if err != nil || (state.State != "succeeded" && state.State != "canceled") {
		t.Fatalf("status=%+v err=%v", state, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "one mutation\n" || effects.Load() != 1 {
		t.Fatalf("effects=%d content=%v error=%v", effects.Load(), data, err)
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
