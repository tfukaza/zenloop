// Package host constructs the same idle SDK sessions for every measurement mode.
package host

import (
	"context"
	"errors"
	"runtime"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

type fakeModel struct{}

func (fakeModel) ModelID() string { return "test" }

func (fakeModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{}, errors.New("benchmark must not invoke a model")
}

// New returns real SDK sessions without model requests or messaging integration.
func New(ctx context.Context, n int) ([]*sdk.Session, error) {
	sessions := make([]*sdk.Session, 0, n)
	for range n {
		s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: fakeModel{}}}, sdk.SessionConfig{})
		if err != nil {
			Close(ctx, sessions)
			return nil, err
		}
		sessions = append(sessions, s)
	}
	return sessions, nil
}

func Close(ctx context.Context, sessions []*sdk.Session) {
	for _, s := range sessions {
		_ = s.Close(ctx)
	}
}

// Stats deliberately avoids forcing GC or changing runtime settings.
func Stats() map[string]any {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return map[string]any{"goroutines": runtime.NumGoroutine(), "heap_bytes": m.HeapAlloc, "total_alloc_bytes": m.TotalAlloc, "mallocs": m.Mallocs, "runtime_bytes": m.Sys - m.HeapReleased}
}
