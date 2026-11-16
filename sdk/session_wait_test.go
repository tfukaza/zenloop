package sdk_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestSessionWaitKeepsIdleAgentAvailable(t *testing.T) {
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("answer"), nil })}})
	if s.Definition().Callbacks.OnEvent != nil {
		t.Fatal("progress callbacks enabled by default")
	}
	for _, prompt := range []string{"first", "follow-up"} {
		task, err := sdk.StartTaskForTest(s, prompt)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = task.Wait(waitCtx); err != nil {
			t.Fatal(err)
		}
		if err = s.WaitIdle(waitCtx); err != nil {
			t.Fatal(err)
		}
		select {
		case <-s.Done():
			t.Fatal("idle agent ended session")
		default:
		}
		waitCtx, cancel := context.WithCancel(waitCtx)
		cancel()
		if err = s.WaitClosed(waitCtx); !errors.Is(err, context.Canceled) {
			t.Fatalf("wait: %v", err)
		}
		if s.Closed() {
			t.Fatal("wait canceled the session")
		}
	}
	s.Cancel()
	if err := s.WaitClosed(waitCtx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Done():
	default:
		t.Fatal("Wait returned before Done")
	}
}

func TestSessionShutdownWithoutClose(t *testing.T) {
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	for _, backendCancel := range []bool{false, true} {
		t.Run(map[bool]string{false: "Cancel", true: "backend cancellation"}[backendCancel], func(t *testing.T) {
			backend, cancel := context.WithCancel(waitCtx)
			defer cancel()
			broker := lifecycleBroker(t)
			s, err := sdk.NewSession(backend, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("answer"), nil })}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: broker})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			sub, err := s.Observe(waitCtx)
			if err != nil {
				t.Fatal(err)
			}
			if backendCancel {
				cancel()
			} else {
				s.Cancel()
			}
			if err = s.WaitClosed(waitCtx); err != nil {
				t.Fatal(err)
			}
			if _, err = s.Files().ReadText(waitCtx, "anything", 0); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("filesystem not closed: %v", err)
			}
			for range sub.Changed {
			}
			if _, err = broker.Register(waitCtx, "still-shared"); err != nil {
				t.Fatalf("host broker closed: %v", err)
			}
		})
	}
}

type shutdownGateBroker struct {
	messaging.Broker
	entered, release chan struct{}
	calls            atomic.Int32
	once             sync.Once
	failure          error
}

func (b *shutdownGateBroker) Unregister(ctx context.Context, id string) error {
	b.calls.Add(1)
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return errors.Join(b.Broker.Unregister(ctx, id), b.failure)
}

func TestRootTaskEndJoinsSharedCleanup(t *testing.T) {
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	failure := errors.New("cleanup failed")
	b := &shutdownGateBroker{Broker: lifecycleBroker(t), entered: make(chan struct{}), release: make(chan struct{}), failure: failure}
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(b.release) }) })
	s, err := sdk.NewSession(waitCtx, &sdk.Agent{Parameters: agentctx.AgentParameters{DeleteOnTaskEnd: true, Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		return completion("retained result"), nil
	})}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: b})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { release.Do(func() { close(b.release) }); _ = s.Close(context.Background()) })
	task, err := sdk.StartTaskForTest(s, "finish")
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(waitCtx)
	if err != nil || result.Text != "retained result" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	awaitSignal(t, b.entered, "unregister entry")
	select {
	case <-s.Done():
		t.Fatal("shutdown skipped blocked cleanup")
	default:
	}
	if !s.Closed() {
		t.Fatal("root deletion left admission open")
	}
	results := make(chan error, 4)
	for i := range 4 {
		go func() {
			if i%2 == 0 {
				results <- s.Close(waitCtx)
			} else {
				results <- s.WaitClosed(waitCtx)
			}
		}()
	}
	release.Do(func() { close(b.release) })
	for range 4 {
		if err := awaitError(t, results, "shared shutdown"); !errors.Is(err, failure) {
			t.Fatalf("cleanup error: %v", err)
		}
	}
	if b.calls.Load() != 1 {
		t.Fatalf("unregister called %d times", b.calls.Load())
	}
	if err = s.WaitClosed(waitCtx); !errors.Is(err, failure) {
		t.Fatalf("recorded error lost: %v", err)
	}
	again, err := task.Wait(waitCtx)
	if err != nil || again.Text != result.Text {
		t.Fatalf("cleanup changed task result: %+v %v", again, err)
	}
}

func TestRootDeletionEndsSessionAndJoinsDescendants(t *testing.T) {
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	entered := make(chan struct{})
	child := &sdk.Agent{Name: "child", Description: "worker", Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
		close(entered)
		<-ctx.Done()
		return model.Response{}, ctx.Err()
	})}}
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("idle"), nil })}, Subagents: []*sdk.Agent{child}})
	_, task, err := sdk.SpawnForTest(s, "child", "work", sdk.SpawnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "child entry")
	if err = s.Delete(waitCtx); err != nil {
		t.Fatal(err)
	}
	if err = s.WaitClosed(waitCtx); err != nil {
		t.Fatal(err)
	}
	if _, err = task.Wait(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("child not canceled: %v", err)
	}
	if len(s.Agents()) != 0 {
		t.Fatal("descendants retained after deletion")
	}
}

func TestSessionCancelFromProgressCallback(t *testing.T) {
	var s *sdk.Session
	s = mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("answer"), nil })}, Callbacks: sdk.AgentCallbacks{OnEvent: []sdk.EventCallback{func(c sdk.EventContext) {
		if c.Event.Kind == sdk.ModelStart {
			s.Cancel()
		}
	}}}})
	task, err := sdk.StartTaskForTest(s, "stop from callback")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err = s.WaitClosed(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = task.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("task not canceled: %v", err)
	}
}
