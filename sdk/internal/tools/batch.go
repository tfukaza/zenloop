// Package tools runs tool batches and keeps their results in call order.
package tools

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/tfukaza/zenloop/sdk/model"
)

// ExecuteBatch runs at most limit calls at a time. Dequeue observes the time a
// worker takes a call, including calls canceled before execution.
func ExecuteBatch(ctx context.Context, calls model.List[model.ToolCall], limit int, dequeue func(model.ToolCall), invoke func(context.Context, model.ToolCall) model.ToolResult) ([]model.ToolResult, int) {
	results := make([]model.ToolResult, calls.Len())
	for i, call := range calls.All() {
		results[i] = model.NewToolResult(model.ToolResultInput{CallID: call.ID(), Name: call.Name(), Error: &model.ToolError{Message: "tool was canceled before execution"}})
	}
	jobs := make(chan int)
	var workers sync.WaitGroup
	var started atomic.Int64
	for range min(limit, calls.Len()) {
		workers.Go(func() {
			for i := range jobs {
				call := calls.At(i)
				if dequeue != nil {
					dequeue(call)
				}
				if ctx.Err() != nil {
					continue
				}
				started.Add(1)
				results[i] = invoke(ctx, call)
			}
		})
	}
dispatch:
	for i := range calls.All() {
		select {
		case <-ctx.Done():
			break dispatch
		case jobs <- i:
		}
	}
	close(jobs)
	workers.Wait()
	return results, int(started.Load())
}
