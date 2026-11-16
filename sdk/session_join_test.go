package sdk

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestCloseRetriesAndConcurrentCallersJoinOwnedWork(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s, err := NewSession(t.Context(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptResponse(func(context.Context, model.Request) (model.Response, error) {
		close(entered)
		<-release
		return model.Response{}, context.Canceled
	})}}, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { once.Do(func() { close(release) }); _ = s.Close(context.Background()) })
	if _, err = StartTaskForTest(s, "work"); err != nil {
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
