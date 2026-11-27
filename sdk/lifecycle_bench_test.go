package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/internal/tooltest"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// BenchmarkLifecycleCallbacks compares unset hooks with no-op hooks on identical
// candidate paths. Use fixed iterations because completed task/work handles stay
// retained. Background measures tool hooks and completion draining; its only task
// and model invocation establish a stopped agent outside the timed loop.
func BenchmarkLifecycleCallbacks(b *testing.B) {
	for _, background := range []bool{false, true} {
		for _, enabled := range []bool{false, true} {
			path, hooks := "foreground", "unset"
			if background {
				path = "background"
			}
			if enabled {
				hooks = "noop"
			}
			b.Run(path+"/"+hooks, func(b *testing.B) {
				ctx, cancel := context.WithTimeout(b.Context(), 30*time.Second)
				defer cancel()
				callbacks := sdk.AgentCallbacks{}
				if enabled {
					callbacks = sdk.AgentCallbacks{
						BeforeTask: []sdk.BeforeTaskCallback{func(sdk.TaskContext) error { return nil }}, AfterTask: []sdk.AfterTaskCallback{func(sdk.TaskResultContext) {}},
						BeforeModel: []sdk.BeforeModelCallback{func(sdk.ModelRequestContext) error { return nil }}, AfterModel: []sdk.AfterModelCallback{func(sdk.ModelResultContext) {}},
						BeforeTool: []sdk.BeforeToolCallback{func(sdk.ToolCallContext) error { return nil }}, AfterTool: []sdk.AfterToolCallback{func(sdk.ToolResultContext) {}},
					}
				}
				var modelCalls, executions atomic.Int64
				entered := make(chan struct{})
				m := modelFunc(func(c context.Context, r model.Request) (model.Response, error) {
					n := modelCalls.Add(1)
					if background {
						if n != 1 {
							return model.Response{}, errors.New("stopped agent resumed")
						}
						close(entered)
						<-c.Done()
						return model.Response{}, c.Err()
					}
					if r.Messages().Len() == 0 {
						return model.Response{}, errors.New("empty request")
					}
					last := r.Messages().At(r.Messages().Len() - 1)
					switch last.Role() {
					case model.User:
						if last.Text() != "work" {
							return model.Response{}, fmt.Errorf("unexpected task: %q", last.Text())
						}
						return batch(call("call", "echo")), nil
					case model.Tool:
						if last.ToolResults().Len() != 1 || last.ToolResults().At(0).CallID() != r.Messages().At(r.Messages().Len()-2).ToolCalls().At(0).ID() || r.Messages().At(r.Messages().Len()-2).ToolCalls().At(0).ProviderID() != "call" || last.ToolResults().At(0).HasError() || last.ToolResults().At(0).Data().String() != `{"text":"ok"}` {
							return model.Response{}, errors.New("unexpected tool result")
						}
						return completion("done"), nil
					default:
						return model.Response{}, fmt.Errorf("unexpected request role %q", last.Role())
					}
				})
				var executable tool.Tool = tooltest.Fixture{Spec: spec("echo"), Fn: func(tool.Context, json.RawMessage) (json.RawMessage, error) {
					executions.Add(1)
					return json.RawMessage(`{"text":"ok"}`), nil
				}}
				if background {
					var err error
					executable, err = tool.WithExecution(executable, tool.ExecutionOptions{Mode: tool.BackgroundOnly})
					if err != nil {
						b.Fatal(err)
					}
				}
				s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}, Tools: []tool.Tool{executable}, Callbacks: callbacks}, sdk.SessionConfig{WorkingDir: b.TempDir()})
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() { _ = s.Close(context.Background()) })
				if background {
					task, err := sdk.StartTaskForTest(s, "hold")
					if err != nil {
						b.Fatal(err)
					}
					select {
					case <-entered:
					case <-ctx.Done():
						b.Fatal(ctx.Err())
					}
					task.Cancel()
					if _, err := task.Wait(ctx); !errors.Is(err, context.Canceled) {
						b.Fatalf("stop setup: %v", err)
					}
				}
				initialCalls := modelCalls.Load()
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					if background {
						run, err := s.StartTool("echo", json.RawMessage(`{}`))
						if err != nil {
							b.Fatal(err)
						}
						result, err := run.Wait(ctx)
						if err != nil || string(result.Data) != `{"text":"ok"}` {
							b.Fatalf("background result: %v %v", result, err)
						}
					} else {
						task, err := sdk.StartTaskForTest(s, "work")
						if err != nil {
							b.Fatal(err)
						}
						result, err := task.Wait(ctx)
						if err != nil || result.Text != "done" {
							b.Fatalf("task result: %+v %v", result, err)
						}
					}
					if err := s.WaitIdle(ctx); err != nil {
						b.Fatal(err)
					}
					b.StopTimer()
					if err := s.EditContext(ctx, func(c sdk.ContextEditContext) error { return c.Editor.Replace(sdk.ContextWindow{}) }); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
				expectedCalls := int64(2 * b.N)
				expectedTasks, expectedWork := b.N, 0
				if background {
					expectedCalls = 0
					expectedTasks = 1
					expectedWork = b.N
				}
				if modelCalls.Load()-initialCalls != expectedCalls || executions.Load() != int64(b.N) || len(s.Tasks()) != expectedTasks || len(s.Background()) != expectedWork {
					b.Fatalf("changed workload: model calls=%d tool executions=%d tasks=%d work=%d", modelCalls.Load()-initialCalls, executions.Load(), len(s.Tasks()), len(s.Background()))
				}
				b.ReportMetric(float64(expectedCalls)/float64(b.N), "model-calls/op")
				b.ReportMetric(float64(executions.Load())/float64(b.N), "tool-calls/op")
			})
		}
	}
}
