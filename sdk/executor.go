package sdk

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type toolExecutor struct {
	agent      *Session
	definition *preparedDefinition
	registry   *tool.Registry
	limit      int
	timeout    time.Duration
	taskID     string
	emit       func(Event)
}

func (e toolExecutor) execute(ctx context.Context, calls model.List[model.ToolCall]) ([]model.ToolResult, int) {
	results := make([]model.ToolResult, calls.Len())
	for i, call := range calls.All() {
		results[i] = model.NewToolResult(model.ToolResultInput{CallID: call.ID(), Name: call.Name(), Error: &model.ToolError{Message: "tool was canceled before execution"}})
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	var count atomic.Int64
	for range min(e.limit, calls.Len()) {
		wg.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					continue
				}
				count.Add(1)
				results[i] = e.invoke(ctx, calls.At(i))
			}
		})
	}
schedule:
	for i := range calls.All() {
		select {
		case <-ctx.Done():
			break schedule
		case jobs <- i:
		}
	}
	close(jobs)
	wg.Wait()
	return results, int(count.Load())
}

func (e toolExecutor) invoke(ctx context.Context, call model.ToolCall) (result model.ToolResult) {
	output := model.ToolResultInput{CallID: call.ID(), Name: call.Name()}
	defer func() { result = model.NewToolResult(output) }()
	started := time.Now()
	e.emit(Event{Kind: ToolStart, CallID: call.ID(), ToolName: call.Name()})
	toolCtx := ctx
	cancel := func() {}
	defer func() { cancel() }()
	var err error
	finishedExecution := false
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("tool panic")
		}
		if !finishedExecution && toolCtx.Err() != nil {
			err = toolCtx.Err()
		}
		if err != nil {
			output.Error = &model.ToolError{Message: err.Error()}
		}
		e.emit(Event{Kind: ToolEnd, CallID: call.ID(), ToolName: call.Name(), Duration: time.Since(started), Err: err})
	}()
	prepared, prepareErr := e.registry.PrepareCall(call)
	if prepareErr != nil {
		err = prepareErr
		return result
	}
	if prepared.Background {
		if ctx.Err() != nil {
			err = ctx.Err()
			return result
		}
		r, startErr := e.agent.startTool(e.definition, call, prepared)
		err = startErr
		if err == nil {
			snapshot := r.Snapshot()
			output.Work = &snapshot
		}
		return result
	}
	timeout := e.timeout
	if prepared.Options.Timeout > 0 {
		timeout = prepared.Options.Timeout
	}
	executionCtx, executionCancel := context.WithTimeout(ctx, timeout)
	toolCtx, cancel = executionCtx, executionCancel
	output.Data, err, _ = e.agent.executeTool(toolCtx, e.definition, e.taskID, "", call, prepared.Tool, slices.Clone(prepared.Arguments))
	finishedExecution = true
	return result
}
