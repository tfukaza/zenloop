package testkit

import (
	"context"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

type TraceObservation struct {
	context.Context
	Event tracing.Event
}

type EventProcessor struct {
	tracing.ProcessorBase
	mu        sync.Mutex
	Callbacks []func(TraceObservation)
}

func (p *EventProcessor) OnEvent(ctx context.Context, e tracing.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, callback := range p.Callbacks {
		callback(TraceObservation{Context: ctx, Event: e})
	}
}

func TraceEvents(t *testing.T, callbacks ...[]func(TraceObservation)) *tracing.Provider {
	t.Helper()
	processor := new(EventProcessor)
	for _, list := range callbacks {
		processor.Callbacks = append(processor.Callbacks, list...)
	}
	p, err := tracing.NewProvider(tracing.Config{Processors: []tracing.Processor{processor}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return p
}

func WithTraceConfig(cfg sdk.SessionConfig, p *tracing.Provider) sdk.SessionConfig {
	cfg.Tracing = p
	return cfg
}

func EventUsage(e tracing.Event) model.Usage {
	u := model.Usage{InputTokens: int64(e.Measurements["model.input_tokens"]), OutputTokens: int64(e.Measurements["model.output_tokens"]), TotalTokens: int64(e.Measurements["model.total_tokens"])}
	if n, ok := e.Measurements["model.cached_input_tokens"]; ok {
		u.CachedInputTokens = new(int64(n))
	}
	if n, ok := e.Measurements["model.cache_write_tokens"]; ok {
		u.CacheWriteTokens = new(int64(n))
	}
	if n, ok := e.Measurements["model.reasoning_tokens"]; ok {
		u.ReasoningTokens = new(int64(n))
	}
	return u
}
