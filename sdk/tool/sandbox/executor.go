package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/wire"
	"github.com/tfukaza/zenloop/sdk/wordid"
)

func (e *Executor) run(c tool.Context, mode, source string) (data tool.Result, err error) {
	defer func() {
		if c.Err() != nil {
			err = errors.Join(c.Err(), err)
		}
	}()
	ctx, cancel := context.WithCancel(c.Context)
	defer cancel()
	if err = ctx.Err(); err != nil {
		return tool.Result{}, err
	}
	registry, err := e.permittedRegistry(c.AllowTool)
	if err != nil {
		return tool.Result{}, err
	}
	if c.ResolveTool != nil {
		tools := make([]tool.Tool, 0, len(registry.Names()))
		for _, name := range registry.Names() {
			t, _ := registry.Lookup(name)
			if bound, ok := c.ResolveTool(name); ok {
				t = bound
			}
			tools = append(tools, t)
		}
		registry, err = tool.NewRegistry(tools)
		if err != nil {
			return tool.Result{}, err
		}
	}
	catalog, err := registry.ResolveDefinitions(tool.DescriptionContext{Context: ctx, Agent: c.Agent, AllowTool: c.AllowTool})
	if err != nil {
		return tool.Result{}, err
	}
	process, err := e.backend.Start(ctx, c.Files.WorkingDir())
	if err != nil {
		return tool.Result{}, err
	}
	if process == nil {
		return tool.Result{}, fmt.Errorf("sandbox backend returned no process")
	}
	defer func() {
		cancel()
		cleanup, stop := context.WithTimeout(context.WithoutCancel(c.Context), 10*time.Second)
		defer stop()
		err = errors.Join(err, process.Close(cleanup))
	}()
	stdin, stdout := process.Stdin(), process.Stdout()
	if stdin == nil || stdout == nil {
		return tool.Result{}, fmt.Errorf("sandbox backend returned nil protocol streams")
	}
	closePipes := func() { _ = stdin.Close(); _ = stdout.Close() }
	stop := context.AfterFunc(ctx, closePipes)
	defer stop()
	defer closePipes()
	writer := &wire.Writer{W: stdin}
	if err = writer.Write(wire.Frame{Type: "start", Protocol: 3, MaxPayloadBytes: e.maxPayloadBytes, Mode: mode, Source: source, Catalog: catalog}); err != nil {
		return tool.Result{}, fmt.Errorf("sandbox transport failed")
	}
	writer.Limit = wire.FrameLimit(e.maxPayloadBytes)
	return e.exchange(ctx, c, stdout, writer)
}

func (e *Executor) exchange(parent context.Context, c tool.Context, input io.Reader, writer *wire.Writer) (tool.Result, error) {
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	closePipes := func() {
		if c, ok := input.(io.Closer); ok {
			_ = c.Close()
		}
		if c, ok := writer.W.(io.Closer); ok {
			_ = c.Close()
		}
	}
	stop := context.AfterFunc(ctx, closePipes)
	defer stop()
	defer closePipes()
	pending := make(chan struct{}, 4)
	var lastID uint64
	for {
		frame, err := wire.ReadLimit(input, wire.FrameLimit(e.maxPayloadBytes))
		if err != nil {
			if ctx.Err() != nil {
				return tool.Result{}, ctx.Err()
			}
			return tool.Result{}, fmt.Errorf("sandbox transport ended without a result")
		}
		switch frame.Type {
		case "exit":
			if frame.Output == nil {
				return tool.Result{}, fmt.Errorf("invalid sandbox exit")
			}
			if len(frame.Output.Stdout) > wire.MaxOutput || len(frame.Output.Stderr) > wire.MaxOutput {
				return tool.Result{}, fmt.Errorf("sandbox output exceeds limit")
			}
			data, _ := json.Marshal(frame.Output)
			var parts []model.ContentPart
			if len(frame.Content) > 0 {
				parts = append([]model.ContentPart{{Text: string(data)}}, frame.Content...)
			}
			encodedContent, _ := json.Marshal(parts)
			if len(data)+len(encodedContent) > e.maxPayloadBytes {
				return tool.Result{Data: data}, fmt.Errorf("emitted result exceeds sandbox payload limit")
			}

			if frame.Error != nil {
				return tool.Result{Data: data, Content: parts}, fmt.Errorf("%s", frame.Error.Message)
			}
			return tool.Result{Data: data, Content: parts}, nil
		case "call":
			if frame.ID == 0 || frame.ID <= lastID || len(frame.Arguments) > e.maxPayloadBytes {
				return tool.Result{}, fmt.Errorf("invalid sandbox call")
			}
			lastID = frame.ID
			select {
			case pending <- struct{}{}:
			default:
				if writer.Write(wire.Frame{Type: "result", ID: frame.ID, Error: &model.ToolError{Message: "sandbox call capacity exceeded"}}) != nil {
					return tool.Result{}, fmt.Errorf("sandbox transport failed")
				}
				continue
			}
			workers.Go(func() {
				defer func() { <-pending }()
				response := wire.Frame{Type: "result", ID: frame.ID}
				select {
				case e.permits <- struct{}{}:
				case <-ctx.Done():
					return
				}
				defer func() { <-e.permits }()
				if ctx.Err() != nil {
					return
				}
				ids := c.IDs
				if ids == nil {
					ids = wordid.Local()
				}
				id, callErr := ids.Next(ctx, frame.Name)
				var result tool.Result
				if callErr == nil {
					call := model.NewToolCall(model.ToolCallInput{ID: id, Name: frame.Name, Arguments: frame.Arguments})
					if c.AllowTool != nil && !c.AllowTool(frame.Name) {
						callErr = fmt.Errorf("tool %q is not permitted", frame.Name)
					} else if c.InvokeTool != nil {
						result, callErr = c.InvokeTool(ctx, e.registry, call)
					} else {
						child := tool.Context{Context: ctx, CallID: id, Agent: c.Agent.Clone(), Files: c.Files, Resources: c.Resources, IDs: ids, AllowTool: c.AllowTool}
						result, callErr = e.registry.Invoke(child, call)
					}
				}
				encodedResult, encodeErr := json.Marshal(result)
				contentBytes := 0
				if result.Content != nil {
					encodedContent, _ := json.Marshal(result.Content)
					contentBytes = len(encodedContent)
				}
				if encodeErr != nil || len(result.Data)+contentBytes > e.maxPayloadBytes || len(encodedResult) > e.maxPayloadBytes+64 {
					result = tool.Result{}
					callErr = fmt.Errorf("tool result exceeds sandbox limit")
				}
				response.Data = result.Data
				response.Content = result.Content
				if callErr != nil {
					response.Error = &model.ToolError{Message: callErr.Error()}
				}
				if writer.Write(response) != nil {
					cancel()
				}
			})
		default:
			return tool.Result{}, fmt.Errorf("invalid sandbox message")
		}
	}
}
