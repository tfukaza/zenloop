package sdk_test

import (
	"context"
	"errors"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/work"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestSessionWaitKeepsIdleAgentAvailable(t *testing.T) {
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("answer"), nil })}})

	for _, prompt := range []string{"first", "follow-up"} {
		task, err := startTask(s, prompt)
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
	task, err := startTask(s, "finish")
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

func TestSessionCancelFromProgressCallback(t *testing.T) {
	var s *sdk.Session
	s = mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) { return completion("answer"), nil })}, Callbacks: sdk.AgentCallbacks{}}, traceEvents(t, []func(traceObservation){func(c traceObservation) {
		if c.Event.Kind == "model_start" {
			s.Cancel()
		}
	}}))
	task, err := startTask(s, "stop from callback")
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

func TestSessionRejectsInvalidSkillSetup(t *testing.T) {
	for _, name := range []string{"duplicate loader"} {
		t.Run(name, func(t *testing.T) {
			setup := sdk.Agent{
				Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
					t.Error("model invoked during invalid setup")
					return completion("unexpected"), nil
				})},
				Skills: []skill.Definition{{Name: "example", Description: "Example", Path: "skills/example/SKILL.md"}},
			}
			setup.Tools = []tool.Tool{tooltest.Fixture{Spec: spec("load_skill")}}
			session, err := sdk.NewSession(t.Context(), &setup, sdk.SessionConfig{WorkingDir: t.TempDir()})
			if err == nil {
				_ = session.Close(context.Background())
				t.Fatal("invalid skill setup accepted")
			}
			var configError *sdk.ConfigError
			if !errors.As(err, &configError) {
				t.Fatalf("setup error: %v", err)
			}
		})
	}
}

func TestAsyncRunRetentionAndWaitIsolation(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
		}
		return completion(req.Messages().At(req.Messages().Len() - 1).Text()), nil
	})}})
	rootID := s.ID()
	r, err := startTask(s, "first")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "provider entry") // Start returned before provider completion.
	if r.Status() != work.Running || r.AgentID() != rootID || r.SessionID() != s.ID() {
		t.Fatal("incorrect task identity/status")
	}
	roster := s.Agents()
	if len(roster) != 1 || roster[0].ID != rootID || roster[0].ActiveTaskID != r.ID() || roster[0].Status != sdk.AgentRunning || s.Closed() {
		t.Fatal("incorrect active roster")
	}
	roster[0].Name = "changed"
	if s.Name() == "changed" {
		t.Fatal("roster aliases config")
	}
	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = r.Wait(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait: %v", err)
	}
	if r.Status() != work.Running {
		t.Fatal("wait canceled work")
	}
	if _, err = startTask(s, "rejected"); !errors.Is(err, sdk.ErrBusy) {
		t.Fatalf("overlap: %v", err)
	}
	close(release)
	first, err := r.Wait(context.Background())
	if err != nil || first.Text != "first" {
		t.Fatalf("result: %+v %v", first, err)
	}
	if s.Snapshot().Status != sdk.AgentIdle || s.ID() != rootID {
		t.Fatal("root not retained idle")
	}
	next, err := startTask(s, "follow-up")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = next.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if next.ID() == r.ID() || r.Status() != work.Completed || len(s.Tasks()) != 2 {
		t.Fatal("task identity/retention lost")
	}
	again, err := r.Wait(context.Background())
	if err != nil || !reflect.DeepEqual(again, first) {
		t.Fatal("old outcome changed")
	}
	history := s.History()
	if history.Len() != 4 || history.At(0).Role() != model.User || history.At(0).Text() != "first" || history.At(2).Text() != "follow-up" {
		t.Fatalf("history: %+v", history)
	}
	if err = s.Close(context.Background()); err != nil || !s.Closed() || len(s.Agents()) != 1 {
		t.Fatal("close discarded retained state")
	}
	if _, err = startTask(s, "closed"); !errors.Is(err, sdk.ErrSessionClosed) {
		t.Fatalf("closed admission: %v", err)
	}
}

func TestSessionShutdownWaitsForCleanup(t *testing.T) {
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
		close(entered)
		<-ctx.Done()
		close(canceled)
		<-release
		return model.Response{}, ctx.Err()
	})}})
	r, err := startTask(s, "task")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "provider entry")
	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err = s.Close(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("close wait: %v", err)
	}
	awaitSignal(t, canceled, "provider cleanup")
	select {
	case <-r.Done():
		t.Fatal("reported done before cleanup")
	default:
	}
	if _, err = startTask(s, "late"); !errors.Is(err, sdk.ErrSessionClosed) {
		t.Fatal("shutdown admission")
	}
	close(release)
	if err = s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Wait(context.Background()); !errors.Is(err, context.Canceled) || r.Status() != work.Canceled {
		t.Fatalf("cancel result/status: %v %s", err, r.Status())
	}
	if s.History().Len() != 1 {
		t.Fatal("shutdown erased history")
	}
}

func TestBackendContextAndOptionalCallbacks(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
		sections, err := promptSections(req.SystemPrompt())
		if err != nil || strings.TrimSpace(sections["system-prompt"]) != "" {
			t.Error("nil prompt callback supplied guidance")
		}
		close(entered)
		<-ctx.Done()
		return model.Response{}, ctx.Err()
	})}}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	r, err := startTask(s, "task")
	if err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, entered, "provider entry")
	cancel()
	waitCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if _, err = r.Wait(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("backend cancellation: %v", err)
	}
	if !s.Closed() {
		t.Fatal("backend cancellation left admission open")
	}
	if _, err = sdk.NewSession(nil, nil, sdk.SessionConfig{}); err == nil {
		t.Fatal("nil context accepted")
	}
}

func TestConcurrentAdmissionAndInspection(t *testing.T) {
	release := make(chan struct{})
	s := mustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
		select {
		case <-release:
			return completion("done"), nil
		case <-ctx.Done():
			return model.Response{}, ctx.Err()
		}
	})}})
	const callers = 16
	outcomes := make(chan error, callers)
	handles := make(chan *sdk.Task, callers)
	for range callers {
		go func() {
			r, err := startTask(s, "message")
			if err == nil {
				handles <- r
			}
			// Exercise management concurrently with admission and background execution.
			_ = s.History()
			_ = s.Snapshot()
			_ = s.Tasks()
			_ = s.Agents()
			_ = s.Closed()
			outcomes <- err
		}()
	}
	accepted := 0
	for range callers {
		err := <-outcomes
		if err == nil {
			accepted++
		} else if !errors.Is(err, sdk.ErrBusy) {
			t.Error(err)
		}
	}
	if accepted != 1 || len(s.Tasks()) != 1 {
		t.Fatalf("accepted %d overlapping tasks", accepted)
	}
	close(release)
	r := <-handles
	if _, err := r.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.History().Len() != 2 {
		t.Fatal("rejected admissions changed history")
	}
}

func TestSessionCloseAfterBrokerClose(t *testing.T) {
	b, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{MaxAgents: 1, MaxChannels: 32, MaxPendingMessages: 1, MaxPendingBytes: 100, MaxInboxMessages: 1, MaxInboxBytes: 100, MaxMessageBytes: 100}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: newScriptedModel(t, "root")}}, sdk.SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: t.TempDir(), Messaging: b, Delivery: sdk.DeliveryConfig{DisableIdleWakeup: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()); _ = b.Close(context.Background()) })
	if err = b.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = s.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCloseRetriesAndConcurrentCallersJoinOwnedWork(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: modelFunc(func(context.Context, model.Request) (model.Response, error) {
		close(entered)
		<-release
		return model.Response{}, context.Canceled
	})}}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { once.Do(func() { close(release) }); _ = s.Close(context.Background()) })
	if _, err = s.StartInputTask(sdk.UserMessage{Text: "work"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	expired, expire := context.WithCancel(ctx)
	expire()
	for range 20 {
		if err = s.Close(expired); !errors.Is(err, context.Canceled) {
			t.Fatalf("close retry: %v", err)
		}
	}
	results := make(chan error, 3)
	for range 3 {
		go func() { results <- s.Close(ctx) }()
	}
	select {
	case err := <-results:
		t.Fatalf("close returned before owned work: %v", err)
	default:
	}
	once.Do(func() { close(release) })
	for range 3 {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
