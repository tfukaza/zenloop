package sdk_test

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
)

// BenchmarkScheduler measures N child workers and one stopped coordinator.
// Construction and child-history resets are excluded. Completed tasks and the
// coordinator's completion history stay retained, so compare revisions using a
// fixed iteration count.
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
				m := modelFunc(func(_ context.Context, r model.Request) (model.Response, error) {
					calls.Add(1)
					if r.Messages().Len() > 0 && r.Messages().At(r.Messages().Len()-1).Text() != "ready" {
						delivered <- struct{}{}
					}
					return completion("done"), nil
				})
				child := &sdk.Agent{Name: "worker", Description: "benchmark worker", Parameters: agentctx.AgentParameters{Model: m}}
				rootEntered := make(chan struct{})
				rootModel := modelFunc(func(ctx context.Context, _ model.Request) (model.Response, error) {
					close(rootEntered)
					<-ctx.Done()
					return model.Response{}, ctx.Err()
				})

				s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: rootModel}, Subagents: []*sdk.Agent{child}}, sdk.SessionConfig{WorkingDir: b.TempDir(), Messaging: broker, WorkLimits: sdk.WorkLimits{MaxSubagentTasks: count}})
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() {
					if s != nil {
						_ = s.Close(context.Background())
					}
				})
				rootTask, err := startTask(s, "hold")
				if err != nil {
					b.Fatal(err)
				}
				select {
				case <-rootEntered:
				case <-ctx.Done():
					b.Fatal(ctx.Err())
				}
				rootTask.Cancel()
				if _, err := rootTask.Wait(ctx); !errors.Is(err, context.Canceled) {
					b.Fatalf("stopped coordinator: %v", err)
				}
				agents, err := s.PrepareChildren(slices.Repeat([]sdk.SpawnRequest{{Name: "worker"}}, count)...)
				if err != nil {
					b.Fatal(err)
				}
				for _, a := range agents {
					task, err := a.StartAssignment("ready")
					if err != nil {
						b.Fatal(err)
					}
					if _, err = task.Wait(ctx); err != nil {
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
				var tasks int
				for _, a := range agents {
					tasks += len(a.Tasks()) - 1
				}
				expected := 0
				if burst {
					expected = count * b.N
				}
				coordinatorTasks := 0
				for _, task := range s.Tasks() {
					if task.AgentID() == s.ID() {
						coordinatorTasks++
					}
				}
				if modelCalls != int64(expected) || tasks != expected || coordinatorTasks != 1 {
					b.Fatalf("workload changed: calls=%d tasks=%d coordinator tasks=%d expected=%d", modelCalls, tasks, coordinatorTasks, expected)
				}
				b.ReportMetric(float64(modelCalls)/float64(b.N), "model-calls/op")
				b.ReportMetric(float64(tasks)/float64(b.N), "task-admissions/op")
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
