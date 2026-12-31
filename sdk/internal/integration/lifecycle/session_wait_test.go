package lifecycle_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestSessionShutdownWithoutClose(t *testing.T) {
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	for _, backendCancel := range []bool{false, true} {
		t.Run(map[bool]string{false: "Cancel", true: "backend cancellation"}[backendCancel], func(t *testing.T) {
			backend, cancel := context.WithCancel(waitCtx)
			defer cancel()
			broker := testkit.LifecycleBroker(t)
			s, err := sdk.NewSession(backend, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("answer"), nil })}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: broker})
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

func TestSessionRejectsInvalidSkillSetup(t *testing.T) {
	for _, name := range []string{"duplicate loader"} {
		t.Run(name, func(t *testing.T) {
			setup := sdk.Agent{
				Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
					t.Error("model invoked during invalid setup")
					return testkit.Completion("unexpected"), nil
				})},
				Skills: []skill.Definition{{Name: "example", Description: "Example", Path: "skills/example/SKILL.md"}},
			}
			setup.Tools = []tool.Tool{tooltest.Fixture{Spec: testkit.Spec("load_skill")}}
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
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
		}
		return testkit.Completion(req.Messages().At(req.Messages().Len() - 1).Text()), nil
	})}})
	rootID := s.ID()
	if err := s.Start("first"); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "provider entry") // Start returned before provider completion.
	roster := s.Agents()
	if len(roster) != 1 || roster[0].ID != rootID || roster[0].Status != sdk.AgentRunning || s.Closed() {
		t.Fatal("incorrect active roster")
	}
	roster[0].Name = "changed"
	if s.Name() == "changed" {
		t.Fatal("roster aliases config")
	}
	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Wait(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait: %v", err)
	}
	if s.Snapshot().Status != sdk.AgentRunning {
		t.Fatal("wait canceled work")
	}
	if err := s.Start("rejected"); !errors.Is(err, sdk.ErrBusy) {
		t.Fatalf("overlap: %v", err)
	}
	close(release)
	first, err := s.Wait(t.Context())
	if err != nil || first.Text != "first" {
		t.Fatalf("result: %+v %v", first, err)
	}
	if s.Snapshot().Status != sdk.AgentIdle || s.ID() != rootID {
		t.Fatal("root not retained idle")
	}
	if err := s.StartInput(sdk.UserMessage{Text: "invalid", Content: []model.ContentPart{{Text: "also invalid"}}}); err == nil {
		t.Fatal("conflicting input passed validation")
	}
	if again, err := s.Wait(t.Context()); err != nil || !reflect.DeepEqual(again, first) {
		t.Fatalf("failed admission replaced the result: %+v %v", again, err)
	}
	if err := s.Start("follow-up"); err != nil {
		t.Fatal(err)
	}
	if next, err := s.Wait(t.Context()); err != nil || next.Text != "follow-up" {
		t.Fatalf("follow-up did not replace the result: %+v %v", next, err)
	}
	history := s.History()
	if history.Len() != 4 || history.At(0).Role() != model.User || history.At(0).Text() != "first" || history.At(2).Text() != "follow-up" {
		t.Fatalf("history: %+v", history)
	}
	if err = s.Close(context.Background()); err != nil || !s.Closed() || len(s.Agents()) != 1 {
		t.Fatal("close discarded retained state")
	}
	if err := s.Start("closed"); !errors.Is(err, sdk.ErrSessionClosed) {
		t.Fatalf("closed admission: %v", err)
	}
}

func TestSessionCloseAfterBrokerClose(t *testing.T) {
	b, err := embedded.New(t.Context(), messaging.Config{Limits: messaging.Limits{MaxAgents: 1, MaxChannels: 32, MaxPendingMessages: 1, MaxPendingBytes: 100, MaxInboxMessages: 1, MaxInboxBytes: 100, MaxMessageBytes: 100}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.NewScriptedModel(t, "root")}}, sdk.SessionConfig{WorkingDir: t.TempDir(), TranscriptDir: t.TempDir(), Messaging: b, Delivery: sdk.DeliveryConfig{DisableIdleWakeup: true}})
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

func TestSessionWaitKeepsIdleAgentAvailable(t *testing.T) {
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWait()
	s := testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("answer"), nil })}})

	for _, prompt := range []string{"first", "follow-up"} {
		if _, err := testkit.Run(s, waitCtx, prompt); err != nil {
			t.Fatal(err)
		}
		select {
		case <-s.Done():
			t.Fatal("idle agent ended session")
		default:
		}
		waitCtx, cancel := context.WithCancel(waitCtx)
		cancel()
		if err := s.WaitClosed(waitCtx); !errors.Is(err, context.Canceled) {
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

func TestSessionCancelFromProgressCallback(t *testing.T) {
	var s *sdk.Session
	s = testkit.MustSession(t, sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) { return testkit.Completion("answer"), nil })}, Callbacks: sdk.AgentCallbacks{}}, testkit.TraceEvents(t, []func(testkit.TraceObservation){func(c testkit.TraceObservation) {
		if c.Event.Kind == "model_start" {
			s.Cancel()
		}
	}}))
	if err := s.Start("stop from callback"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := s.WaitClosed(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("task not canceled: %v", err)
	}
}

func TestBackendContextAndOptionalCallbacks(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(ctx context.Context, req model.Request) (model.Response, error) {
		sections, err := testkit.PromptSections(req.SystemPrompt())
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
	if err := s.Start("task"); err != nil {
		t.Fatal(err)
	}
	testkit.AwaitSignal(t, entered, "provider entry")
	cancel()
	waitCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if _, err = s.Wait(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("backend cancellation: %v", err)
	}
	if !s.Closed() {
		t.Fatal("backend cancellation left admission open")
	}
	if _, err = sdk.NewSession(nil, nil, sdk.SessionConfig{}); err == nil {
		t.Fatal("nil context accepted")
	}
}

func TestCloseRetriesAndConcurrentCallersJoinOwnedWork(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: testkit.ModelFunc(func(context.Context, model.Request) (model.Response, error) {
		close(entered)
		<-release
		return model.Response{}, context.Canceled
	})}}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { once.Do(func() { close(release) }); _ = s.Close(context.Background()) })
	if err = s.Start("work"); err != nil {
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
