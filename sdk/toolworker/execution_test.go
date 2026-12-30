package toolworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/toolworker/internal/wire"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRawValidationGrantsAndDuplicateIDs(t *testing.T) {
	var calls atomic.Int32
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) { calls.Add(1); return b, nil })
	other := worker.(testTool)
	other.spec.Name = "other"
	endpoint, p := fixture(t, []tool.Tool{worker, other}, Limits{MaxExecutions: 3})
	c := dial(t, endpoint, p.client, []tool.Tool{worker})
	for _, bad := range []string{`{}`, `{"text":1}`, `{"text":"ok","extra":1}`, `[]`, `{"text":"x"} {}`, `{`} {
		_, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "bad-" + bad, Tool: "echo", Arguments: []byte(bad)})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("args %v: %v", bad, err)
		}
	}
	_, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "ungranted", Tool: "other", Arguments: []byte(`{"text":"x"}`)})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("ungranted tool: %v", err)
	}
	for i := range 3 {
		id := fmt.Sprint(i)
		request := &wire.ExecuteRequest{SessionId: c.session, ExecutionId: id, Tool: "echo", Arguments: []byte(`{"text":"x"}`)}
		if _, err := c.rpc.Execute(t.Context(), request); err != nil {
			t.Fatal(err)
		}
		request.Arguments = []byte(`{"text":"changed"}`)
		if _, err := c.rpc.Execute(t.Context(), request); status.Code(err) != codes.AlreadyExists {
			t.Fatalf("duplicate: %v", err)
		}
		state, err := c.Execution(t.Context(), id)
		if err != nil || state.State != "succeeded" {
			t.Fatalf("status=%+v %v", state, err)
		}
	}
	_, err = c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "over-cap", Tool: "echo", Arguments: []byte(`{"text":"x"}`)})
	if status.Code(err) != codes.ResourceExhausted || calls.Load() != 3 {
		t.Fatalf("cap calls=%d err=%v", calls.Load(), err)
	}
}

func TestConcurrencyCancellationAndCloseOwnership(t *testing.T) {
	entered := make(chan struct{}, 4)
	released := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(released) }) }
	defer releaseAll()
	exited := make(chan struct{}, 4)
	worker := echoTool(func(ctx tool.Context, b json.RawMessage) (json.RawMessage, error) {
		entered <- struct{}{}
		<-ctx.Done()
		<-released
		exited <- struct{}{}
		return nil, ctx.Err()
	})
	endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
	c := dial(t, endpoint, p.client, []tool.Tool{worker})
	errorsCh := make(chan error, 4)
	for i := range 4 {
		go func(i int) {
			_, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: fmt.Sprint(i), Tool: "echo", Arguments: []byte(`{"text":"x"}`)})
			errorsCh <- err
		}(i)
	}
	for range 4 {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("handler never entered")
		}
	}
	_, err := c.rpc.Execute(t.Context(), &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "fifth", Tool: "echo", Arguments: []byte(`{"text":"x"}`)})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("concurrency cap: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("close wait cancellation: %v", err)
	}
	// Calls deliberately remain alive after cancellation until the test releases them.
	blocked, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if next, err := Dial(blocked, ClientConfig{Endpoint: endpoint, TLS: p.client, Tools: []tool.Tool{worker}}); err == nil {
		_ = next.Close(blocked)
		t.Error("new session admitted before handlers joined")
	}
	releaseAll()
	for range 4 {
		select {
		case <-exited:
		case <-time.After(3 * time.Second):
			t.Fatal("handler did not finish")
		}
		<-errorsCh
	}
	cleanup, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	if err := c.Close(cleanup); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultLimits(t *testing.T) {
	l, err := (Limits{}).resolve()
	if err != nil || l.MaxConcurrentExecutions != 4 || l.MaxExecutions != 4096 || l.ExecutionTimeout != 2*time.Minute {
		t.Fatalf("defaults %+v %v", l, err)
	}
}

func TestServeListenerFailureCancelsAndJoinsActiveCalls(t *testing.T) {
	entered := make(chan struct{})
	exited := make(chan struct{})
	worker := echoTool(func(ctx tool.Context, _ json.RawMessage) (json.RawMessage, error) {
		close(entered)
		<-ctx.Done()
		close(exited)
		return nil, ctx.Err()
	})
	p := certificates(t)
	s, err := NewServer(ServerConfig{TLS: p.server, AllowedClients: []string{"spiffe://zenloop.test/app"}, Workspace: t.TempDir(), Tools: []tool.Tool{worker}})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, listener) }()
	startup, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	c, err := Dial(startup, ClientConfig{Endpoint: listener.Addr().String(), TLS: p.client, Tools: []tool.Tool{worker}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.conn.Close()
	result := make(chan error, 1)
	go func() {
		_, err := c.rpc.Execute(startup, &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "blocked", Tool: "echo", Arguments: []byte(`{"text":"x"}`)})
		result <- err
	}()
	select {
	case <-entered:
	case <-startup.Done():
		t.Fatal("handler not entered")
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Error("listener failure lost")
		}
	case <-startup.Done():
		t.Fatal("Serve did not return")
	}
	select {
	case <-exited:
	default:
		t.Fatal("Serve returned before active handler joined")
	}
	select {
	case <-result:
	case <-startup.Done():
		t.Fatal("client RPC connection leaked")
	}
}

func TestConcurrentDuplicateNeverEntersHandlerTwice(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	worker := echoTool(func(_ tool.Context, b json.RawMessage) (json.RawMessage, error) {
		entered <- struct{}{}
		<-release
		return b, nil
	})
	endpoint, p := fixture(t, []tool.Tool{worker}, Limits{})
	c := dial(t, endpoint, p.client, []tool.Tool{worker})
	request := &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "concurrent", Tool: "echo", Arguments: []byte(`{"text":"first"}`)}
	done := make(chan error, 1)
	go func() { _, err := c.rpc.Execute(t.Context(), request); done <- err }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first invocation not entered")
	}
	duplicate := &wire.ExecuteRequest{SessionId: c.session, ExecutionId: "concurrent", Tool: "echo", Arguments: []byte(`{"text":"different"}`)}
	if _, err := c.rpc.Execute(t.Context(), duplicate); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("in-flight duplicate %v", err)
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
		t.Fatal("duplicate handler entered")
	default:
	}
}

func TestRemoteShellCancellationClosesChildProcessDescriptors(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("Bash unavailable")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	tools := []tool.Tool{shell.Shell{}}
	endpoint, p := fixture(t, tools, Limits{})
	c := dial(t, endpoint, p.client, tools)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	command := "bash -c " + strconv.Quote("exec 3>/dev/tcp/127.0.0.1/"+port+"; printf ready >&3; sleep 60") + " & wait"
	arguments, err := json.Marshal(shell.ShellInput{Command: command})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := tool.NewRegistry(c.Tools())
	if err != nil {
		t.Fatal(err)
	}
	callCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := registry.Invoke(tool.Context{Context: callCtx}, model.NewToolCall(model.ToolCallInput{Name: "bash", Arguments: arguments}))
		done <- err
	}()
	if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	child, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	if err := child.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	ready := make([]byte, 5)
	if _, err := io.ReadFull(child, ready); err != nil || string(ready) != "ready" {
		t.Fatalf("child readiness %q %v", ready, err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel result: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shell did not stop")
	}
	if _, err := child.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("child descriptor remained live after cancellation: %v", err)
	}
}
