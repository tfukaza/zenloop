package sdk

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestHibernationReadsWithoutLoadingAndWakesOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		var records []CheckpointMessage
		var storeMu sync.Mutex
		var reads atomic.Int32
		var fail atomic.Bool
		unavailable := errors.New("journal unavailable")
		started, release := make(chan struct{}), make(chan struct{})
		m := &scopeValidationModel{}
		a, err := NewSession(ctx, &Agent{Parameters: agentctx.AgentParameters{Model: m}}, SessionConfig{
			WorkingDir: t.TempDir(),
			Checkpoint: func(c Checkpoint) error {
				storeMu.Lock()
				defer storeMu.Unlock()
				if c.Context != nil {
					if c.Context.Replace {
						records = nil
					}
					records = append(records, c.Context.Messages...)
				}
				return nil
			},
			Hibernation: HibernationConfig{IdleTimeout: time.Hour, ReadContext: func(ctx context.Context, _, _ string) ([]CheckpointMessage, error) {
				read := reads.Add(1)
				if fail.Load() {
					return nil, unavailable
				}
				if read == 3 {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				storeMu.Lock()
				defer storeMu.Unlock()
				return slices.Clone(records), nil
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close(context.Background())
		if err := a.EditContext(ctx, func(edit ContextEditContext) error {
			_, err := edit.Editor.AppendUser("saved input")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		outlastIdleTimeout()
		if !a.Snapshot().Hibernated {
			t.Fatal("idle agent remained loaded")
		}
		a.mu.Lock()
		evicted := len(a.history.nodes) == 0
		a.mu.Unlock()
		if !evicted {
			t.Fatal("hibernate retained the agent's context nodes")
		}
		window, err := a.ReadContextWindow(ctx)
		if err != nil || window.Len() != 1 || window.At(0).Message.Text() != "saved input" || !a.Snapshot().Hibernated {
			t.Fatalf("cold history inspection failed: %v", err)
		}
		fail.Store(true)
		if _, err := a.StartInputTask(UserMessage{Text: "failed start"}); !errors.Is(err, unavailable) {
			t.Fatalf("wake error: %v", err)
		}
		if !a.Snapshot().Hibernated || a.Snapshot().ResidencyError == "" || m.calls.Load() != 0 {
			t.Fatal("failed wake changed residency or executed")
		}
		fail.Store(false)
		result, second := make(chan error, 1), make(chan error, 1)
		go func() { result <- a.wake(ctx) }()
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		go func() { second <- a.wake(ctx) }()
		close(release)
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		if err := <-second; err != nil {
			t.Fatal(err)
		}
		if reads.Load() != 3 || a.Snapshot().Hibernated || !a.ContextWindow().Equal(window) {
			t.Fatal("wake duplicated the read, lost history, or left residency cold")
		}
	})
}

func TestHibernationRetainsAcceptedInputAfterReadFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		var saved []CheckpointMessage
		var mu sync.Mutex
		var fail atomic.Bool
		m := &scopeValidationModel{}
		unavailable := errors.New("cold journal read failed")
		a, err := NewSession(ctx, &Agent{Parameters: agentctx.AgentParameters{Model: m}}, SessionConfig{
			WorkingDir: t.TempDir(),
			Checkpoint: func(c Checkpoint) error {
				if c.Context != nil {
					mu.Lock()
					defer mu.Unlock()
					if c.Context.Replace {
						saved = nil
					}
					saved = append(saved, c.Context.Messages...)
				}
				return nil
			},
			Hibernation: HibernationConfig{IdleTimeout: time.Hour, ReadContext: func(context.Context, string, string) ([]CheckpointMessage, error) {
				if fail.Load() {
					return nil, unavailable
				}
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(saved), nil
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close(context.Background())
		if err := a.EditContext(ctx, func(edit ContextEditContext) error {
			_, err := edit.Editor.AppendUser("before")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		outlastIdleTimeout()
		fail.Store(true)
		op, err := a.Submit(ctx, Operation{Input: &UserMessage{Text: "retained"}, Checkpoint: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := a.WaitIdle(ctx); !errors.Is(err, unavailable) {
			t.Fatalf("pending wake failure was hidden: %v", err)
		}
		if pending := a.QueuedMessages(); len(pending) != 1 || pending[0].Text != "retained" || m.calls.Load() != 0 {
			t.Fatalf("pending input after failure: %+v", pending)
		}
		fail.Store(false)
		retry, err := a.Submit(ctx, Operation{Input: &UserMessage{Text: "new input"}, Checkpoint: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, handle := range []*OperationHandle{op, retry} {
			if _, err := handle.Wait(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if err := a.WaitIdle(ctx); err != nil {
			t.Fatal(err)
		}
		var inputs []string
		for _, message := range a.History().All() {
			if message.Role() == model.User {
				inputs = append(inputs, message.Text())
			}
		}
		if !slices.Equal(inputs, []string{"before", "retained", "new input"}) {
			t.Fatalf("recovered input order: %v", inputs)
		}
	})
}

// hibernationStore is a checkpoint sink that serves cold reads and counts them.
// A non-nil hold makes each read wait for it, ignoring cancellation.
type hibernationStore struct {
	mu      sync.Mutex
	records map[string][]CheckpointMessage
	reads   atomic.Int32
	started chan struct{}
	hold    chan struct{}
}

func (s *hibernationStore) checkpoint(c Checkpoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.records == nil {
		s.records = make(map[string][]CheckpointMessage)
	}
	for _, created := range c.CreatedAgents {
		s.records[created.ID] = slices.Clone(created.Messages)
	}
	if c.Context != nil {
		if c.Context.Replace {
			s.records[c.Context.AgentID] = nil
		}
		s.records[c.Context.AgentID] = append(s.records[c.Context.AgentID], c.Context.Messages...)
	}
	return nil
}

func (s *hibernationStore) read(_ context.Context, _, agentID string) ([]CheckpointMessage, error) {
	s.reads.Add(1)
	if s.hold != nil {
		close(s.started)
		<-s.hold
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.records[agentID]), nil
}

// hibernationSession opens a session that can hibernate after an hour of idleness.
func hibernationSession(t *testing.T, store *hibernationStore, root *Agent) *Session {
	t.Helper()
	a, err := NewSession(t.Context(), root, SessionConfig{
		WorkingDir:  t.TempDir(),
		Checkpoint:  store.checkpoint,
		Hibernation: HibernationConfig{IdleTimeout: time.Hour, ReadContext: store.read},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	return a
}

// outlastIdleTimeout advances the bubble's clock well past the idle timeout, so
// the scheduler hibernates every agent that stayed idle throughout.
func outlastIdleTimeout() { time.Sleep(3 * time.Hour) }

func recordInput(t *testing.T, a *Session, text string) {
	t.Helper()
	if err := a.EditContext(t.Context(), func(edit ContextEditContext) error {
		_, err := edit.Editor.AppendUser(text)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// Preparing children needs no conversation, so it leaves a hibernated parent
// cold; forking and editing need the conversation and wake it first.
func TestHibernatedParentWakesOnlyForItsConversation(t *testing.T) {
	synctest.Test(t, testHibernatedParentWakesOnlyForItsConversation)
}

func testHibernatedParentWakesOnlyForItsConversation(t *testing.T) {
	store := new(hibernationStore)
	worker := &Agent{Name: "worker", Description: "worker", Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}
	a := hibernationSession(t, store, &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}, Subagents: []*Agent{worker}})
	recordInput(t, a, "saved input")
	outlastIdleTimeout()
	if !a.Snapshot().Hibernated {
		t.Fatal("idle agent with history stayed loaded")
	}
	for name, prepare := range map[string]func(...SpawnRequest) ([]*Session, error){"Spawn": a.Spawn, "PrepareChildren": a.PrepareChildren} {
		if children, err := prepare(SpawnRequest{Name: "worker", Instruction: "wait"}); err != nil || len(children) != 1 {
			t.Fatalf("%s on a hibernated parent: %d children, %v", name, len(children), err)
		}
		if !a.Snapshot().Hibernated || store.reads.Load() != 0 {
			t.Fatalf("%s woke the parent: hibernated=%v reads=%d", name, a.Snapshot().Hibernated, store.reads.Load())
		}
	}
	fork, err := a.Fork()
	if err != nil {
		t.Fatal(err)
	}
	if a.Snapshot().Hibernated || store.reads.Load() != 1 || fork.History().Len() != 1 || fork.History().At(0).Text() != "saved input" {
		t.Fatalf("fork of a hibernated parent: hibernated=%v reads=%d fork history=%d", a.Snapshot().Hibernated, store.reads.Load(), fork.History().Len())
	}
	outlastIdleTimeout()
	if !a.Snapshot().Hibernated {
		t.Fatal("woken agent did not hibernate again")
	}
	reads := store.reads.Load()
	var seen int
	if err := a.EditContext(t.Context(), func(edit ContextEditContext) error {
		window, err := edit.Editor.Window()
		seen = window.Len()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if a.Snapshot().Hibernated || store.reads.Load() != reads+1 || seen != 1 {
		t.Fatalf("edit of a hibernated agent: hibernated=%v reads %d → %d, saw %d messages", a.Snapshot().Hibernated, reads, store.reads.Load(), seen)
	}
}

// Only an agent with a conversation and nothing left to do hibernates.
func TestHibernationSkipsAgentsThatAreNotIdle(t *testing.T) {
	failure := errors.New("provider failed")
	for _, test := range []struct {
		state      string
		hibernates bool
	}{{"idle after a task", true}, {"never ran", false}, {"stopped", false}, {"failed", false}, {"busy", false}, {"editing", false}} {
		t.Run(test.state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				entered := make(chan struct{}, 1)
				a := hibernationSession(t, new(hibernationStore), &Agent{Parameters: agentctx.AgentParameters{ModelTimeout: 24 * time.Hour, Model: modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
					switch test.state {
					case "failed":
						return model.Response{}, failure
					case "stopped", "busy":
						entered <- struct{}{}
						<-c.Done()
						return model.Response{}, c.Err()
					}
					return transcriptModel{}.Generate(c, r)
				})}})
				check := func() {
					t.Helper()
					outlastIdleTimeout()
					if got := a.Snapshot().Hibernated; got != test.hibernates {
						t.Fatalf("hibernated = %v, want %v", got, test.hibernates)
					}
				}
				switch test.state {
				case "never ran":
					check()
				case "editing":
					recordInput(t, a, "saved input")
					if err := a.EditContext(ctx, func(ContextEditContext) error { check(); return nil }); err != nil {
						t.Fatal(err)
					}
				default:
					task, err := a.StartInputTask(UserMessage{Text: "work"})
					if err != nil {
						t.Fatal(err)
					}
					if test.state == "stopped" || test.state == "busy" {
						select {
						case <-entered:
						case <-ctx.Done():
							t.Fatal(ctx.Err())
						}
					}
					if test.state == "stopped" {
						task.Cancel()
					}
					if test.state != "busy" {
						_, _ = task.Wait(ctx)
						if err := a.WaitIdle(ctx); err != nil {
							t.Fatal(err)
						}
					}
					check()
				}
			})
		})
	}
}

// A closed agent stays cold: waking is refused before the journal is read, and
// a read that was already in flight does not install the conversation.
func TestWakeRefusesClosedAgent(t *testing.T) {
	for _, closing := range []string{"before the read", "during the read"} {
		t.Run(closing, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				store := new(hibernationStore)
				a := hibernationSession(t, store, &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}})
				recordInput(t, a, "saved input")
				outlastIdleTimeout()
				edit := func() error {
					return a.EditContext(ctx, func(ContextEditContext) error {
						t.Error("edit ran on a closed agent")
						return nil
					})
				}
				var err error
				if closing == "before the read" {
					if err := a.Close(ctx); err != nil {
						t.Fatal(err)
					}
					err = edit()
					if store.reads.Load() != 0 {
						t.Fatalf("closed agent read its journal %d times", store.reads.Load())
					}
				} else {
					store.started, store.hold = make(chan struct{}), make(chan struct{})
					result := make(chan error, 1)
					go func() { result <- edit() }()
					select {
					case <-store.started:
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
					a.Cancel()
					close(store.hold)
					err = <-result
					store.hold = nil
				}
				if !errors.Is(err, ErrSessionClosed) || !a.Snapshot().Hibernated {
					t.Fatalf("wake of a closed agent: %v, hibernated=%v", err, a.Snapshot().Hibernated)
				}
				if window, err := a.ReadContextWindow(ctx); err != nil || window.Len() != 1 {
					t.Fatalf("cold inspection after close: %d messages, %v", window.Len(), err)
				}
			})
		})
	}
}
