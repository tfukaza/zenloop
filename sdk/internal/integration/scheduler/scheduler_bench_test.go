package scheduler_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/messaging/embedded"
	"github.com/tfukaza/zenloop/sdk/model"

	"github.com/tfukaza/zenloop/sdk/internal/integration/testkit"
)

// BenchmarkScheduler measures N child workers and one stopped coordinator.
// Construction and child-history resets are excluded. The coordinator keeps its
// conversation, so use a fixed iteration count when comparing revisions.
func BenchmarkScheduler(b *testing.B) {
	for _, count := range []int{1, 8, 32, 128} {
		for _, burst := range []bool{false, true} {
			name := "idle"
			if burst {
				name = "burst"
			}
			b.Run(fmt.Sprintf("%s/%d", name, count), func(b *testing.B) {
				runtime.GC()
				var initial runtime.MemStats
				runtime.ReadMemStats(&initial)
				initialGoroutines := runtime.NumGoroutine()
				ctx, cancel := context.WithTimeout(b.Context(), 30*time.Second)
				defer cancel()
				broker, err := embedded.New(ctx, messaging.Config{Limits: messaging.Limits{MaxAgents: 256, MaxChannels: 8, MaxPendingMessages: 4096, MaxPendingBytes: 4 << 20, MaxInboxMessages: 32, MaxInboxBytes: 1 << 20, MaxMessageBytes: 1024}})
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() {
					if broker != nil {
						_ = broker.Close(context.Background())
					}
				})
				sender, err := broker.Register(ctx, "bench-sender")
				if err != nil {
					b.Fatal(err)
				}
				delivered := make(chan struct{}, count*2)
				var calls atomic.Int64
				m := testkit.ModelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
					calls.Add(1)
					if r.Messages().Len() > 0 && r.Messages().At(r.Messages().Len()-1).Text() != "ready" {
						delivered <- struct{}{}
					}
					return testkit.Completion("done"), nil
				})
				child := &sdk.Agent{Name: "worker", Description: "benchmark worker", Parameters: agentctx.AgentParameters{Model: m}}
				rootEntered := make(chan struct{})
				var coordinatorCalls atomic.Int64
				rootModel := testkit.ModelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
					coordinatorCalls.Add(1)
					close(rootEntered)
					<-ctx.Done()
					return model.Response{}, ctx.Err()
				})

				s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: rootModel}, Subagents: []*sdk.Agent{child}}, sdk.SessionConfig{WorkingDir: b.TempDir(), Messaging: broker, WorkLimits: sdk.WorkLimits{MaxSubagents: count}})
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() {
					if s != nil {
						_ = s.Close(context.Background())
					}
				})
				if err := s.Start("hold"); err != nil {
					b.Fatal(err)
				}
				select {
				case <-rootEntered:
				case <-ctx.Done():
					b.Fatal(ctx.Err())
				}
				s.Stop()
				if _, err := s.Wait(ctx); !errors.Is(err, context.Canceled) {
					b.Fatalf("stopped coordinator: %v", err)
				}
				agents, err := s.PrepareChildren(slices.Repeat([]sdk.SpawnRequest{{Name: "worker"}}, count)...)
				if err != nil {
					b.Fatal(err)
				}
				for _, a := range agents {
					if _, err := testkit.Run(a, ctx, "ready"); err != nil {
						b.Fatal(err)
					}
				}
				if err := s.WaitIdle(ctx); err != nil {
					b.Fatal(err)
				}
				reset := func() {
					for _, a := range agents {
						if err := a.EditContext(ctx, func(c sdk.ContextEditContext) error { return c.Editor.Replace(sdk.ContextWindow{}) }); err != nil {
							b.Fatal(err)
						}
					}
				}
				reset()
				runtime.GC()
				var idle runtime.MemStats
				runtime.ReadMemStats(&idle)
				idleGoroutines := runtime.NumGoroutine()
				initialCalls := calls.Load()
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					if burst {
						for _, a := range agents {
							if _, err := sender.Send(ctx, a.ID(), messaging.Outgoing{Body: "benchmark message"}); err != nil {
								b.Fatal(err)
							}
						}
						for range count {
							select {
							case <-delivered:
							case <-ctx.Done():
								b.Fatal(ctx.Err())
							}
						}
					}
					if err := s.WaitIdle(ctx); err != nil {
						b.Fatal(err)
					}
					if burst {
						b.StopTimer()
						reset()
						b.StartTimer()
					}
				}
				modelCalls := calls.Load() - initialCalls
				expected := 0
				if burst {
					expected = count * b.N
				}
				if modelCalls != int64(expected) || coordinatorCalls.Load() != 1 {
					b.Fatalf("workload changed: model calls=%d coordinator calls=%d expected=%d", modelCalls, coordinatorCalls.Load(), expected)
				}
				// Each worker run consists of one model call.
				b.ReportMetric(float64(modelCalls)/float64(b.N), "model-calls/op")
				b.ReportMetric(float64(modelCalls)/float64(b.N), "run-admissions/op")
				b.ReportMetric(float64(count+1), "agents")
				runtime.GC()
				var drained runtime.MemStats
				runtime.ReadMemStats(&drained)
				b.ReportMetric(float64(int64(idle.HeapAlloc)-int64(initial.HeapAlloc)), "idle-live-B")
				b.ReportMetric(float64(int64(idle.StackInuse)-int64(initial.StackInuse)), "idle-stack-B")
				b.ReportMetric(float64(idleGoroutines-initialGoroutines), "idle-goroutines")
				b.ReportMetric(float64(int64(drained.HeapAlloc)-int64(initial.HeapAlloc)), "drained-live-B")
				b.ReportMetric(float64(int64(drained.StackInuse)-int64(initial.StackInuse)), "drained-stack-B")
				b.ReportMetric(float64(runtime.NumGoroutine()-initialGoroutines), "drained-goroutines")
				if err := s.Close(ctx); err != nil {
					b.Fatal(err)
				}
				if err := broker.Close(ctx); err != nil {
					b.Fatal(err)
				}
				s, broker, sender, agents = nil, nil, nil, nil
				runtime.GC()
				var closed runtime.MemStats
				runtime.ReadMemStats(&closed)
				b.ReportMetric(float64(runtime.NumGoroutine()-initialGoroutines), "closed-goroutines")
				b.ReportMetric(float64(int64(closed.HeapAlloc)-int64(initial.HeapAlloc)), "closed-live-B")
			})
		}
	}
}
