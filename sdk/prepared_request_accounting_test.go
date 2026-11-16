package sdk

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
)

type gatedAccountingCounter struct {
	transcriptModel
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (m *gatedAccountingCounter) CountInputTokens(ctx context.Context, _ model.Request) (model.TokenCount, error) {
	if m.calls.Add(1) == 1 {
		close(m.entered)
	}
	select {
	case <-m.release:
		return model.TokenCount{Known: true, Tokens: 11, Source: "counting_endpoint"}, nil
	case <-ctx.Done():
		return model.TokenCount{}, ctx.Err()
	}
}

func TestReportedInputCountWinsOverPendingPreflight(t *testing.T) {
	for _, test := range []struct {
		name   string
		report model.TokenCount
	}{
		{name: "empty source", report: model.TokenCount{Known: true, Tokens: 23}},
		{name: "custom source", report: model.TokenCount{Known: true, Tokens: 23, Source: "custom_native_usage"}},
		{name: "built-in source", report: model.TokenCount{Known: true, Tokens: 23, Source: "reported_usage"}},
		{name: "explicit zero", report: model.TokenCount{Known: true, Tokens: 0}},
		{name: "unknown", report: model.TokenCount{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			counter := &gatedAccountingCounter{entered: make(chan struct{}), release: make(chan struct{})}
			prepared, err := NewPreparedRequest(counter, model.NewRequest(model.RequestInput{}))
			if err != nil {
				t.Fatal(err)
			}
			type outcome struct {
				count model.TokenCount
				err   error
			}
			finished := make(chan outcome, 1)
			go func() {
				count, err := prepared.TokenCount(ctx)
				finished <- outcome{count, err}
			}()
			select {
			case <-counter.entered:
			case <-ctx.Done():
				t.Fatal("preflight did not start")
			}
			prepared.recordTokenCount(&test.report)
			close(counter.release)
			want := test.report
			if !want.Known {
				want = model.TokenCount{Known: true, Tokens: 11, Source: "counting_endpoint"}
			}
			select {
			case result := <-finished:
				if result.err != nil || result.count != want {
					t.Errorf("pending count = %+v, %v; want %+v", result.count, result.err, want)
				}
			case <-ctx.Done():
				t.Fatal("preflight did not finish")
			}
			if got := prepared.CachedTokenCount(); got != want {
				t.Errorf("cached count = %+v; want %+v", got, want)
			}
			if got, err := prepared.TokenCount(ctx); err != nil || got != want || counter.calls.Load() != 1 {
				t.Errorf("cached lookup = %+v, %v; native calls = %d", got, err, counter.calls.Load())
			}
		})
	}
}
