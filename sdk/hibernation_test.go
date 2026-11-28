package sdk

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestHibernationReadsWithoutLoadingAndWakesOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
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
	now := time.Now()
	a.session.hibernateIdle(now)
	a.session.hibernateIdle(now.Add(time.Hour))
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
}

func TestHibernationRetainsAcceptedInputAfterReadFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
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
	now := time.Now()
	a.session.hibernateIdle(now)
	a.session.hibernateIdle(now.Add(time.Hour))
	fail.Store(true)
	op, err := a.Submit(ctx, Operation{Message: new("retained"), Checkpoint: true})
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
	retry, err := a.Submit(ctx, Operation{Message: new("new input"), Checkpoint: true})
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
}
