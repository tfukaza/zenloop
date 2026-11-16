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

func (e *Executor) run(c tool.Context, mode, source string) (data json.RawMessage, err error) {
	defer func() {
		if c.Err() != nil {
			err = errors.Join(c.Err(), err)
		}
	}()
	ctx, cancel := context.WithCancel(c.Context)
	defer cancel()
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	catalog, err := e.registry.ResolveDefinitions(tool.DescriptionContext{Context: ctx, Agent: c.Agent})
	if err != nil {
		return nil, err
	}
	process, err := e.backend.Start(ctx, c.Files.WorkingDir())
	if err != nil {
		return nil, err
	}
	if process == nil {
		return nil, fmt.Errorf("sandbox backend returned no process")
	}
	defer func() {
		cancel()
		cleanup, stop := context.WithTimeout(context.WithoutCancel(c.Context), 10*time.Second)
		defer stop()
		err = errors.Join(err, process.Close(cleanup))
	}()
	stdin, stdout := process.Stdin(), process.Stdout()
	if stdin == nil || stdout == nil {
		return nil, fmt.Errorf("sandbox backend returned nil protocol streams")
	}
	closePipes := func() { _ = stdin.Close(); _ = stdout.Close() }
	stop := context.AfterFunc(ctx, closePipes)
	defer stop()
	defer closePipes()
	writer := &wire.Writer{W: stdin}
	if err = writer.Write(wire.Frame{Type: "start", Mode: mode, Source: source, Catalog: catalog}); err != nil {
		return nil, fmt.Errorf("sandbox transport failed")
	}
	return e.exchange(ctx, c, stdout, writer)
}

func (e *Executor) exchange(parent context.Context, c tool.Context, input io.Reader, writer *wire.Writer) (json.RawMessage, error) {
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
		frame, err := wire.Read(input)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("sandbox transport ended without a result")
		}
		switch frame.Type {
		case "exit":
			if frame.Output == nil {
				return nil, fmt.Errorf("invalid sandbox exit")
			}
			if len(frame.Output.Stdout) > wire.MaxOutput || len(frame.Output.Stderr) > wire.MaxOutput {
				return nil, fmt.Errorf("sandbox output exceeds limit")
			}
			data, _ := json.Marshal(frame.Output)
			if frame.Error != nil {
				return data, fmt.Errorf("%s", frame.Error.Message)
			}
			return data, nil
		case "call":
			if frame.ID == 0 || frame.ID <= lastID || len(frame.Arguments) > wire.MaxPayload {
				return nil, fmt.Errorf("invalid sandbox call")
			}
			lastID = frame.ID
			select {
			case pending <- struct{}{}:
			default:
				if writer.Write(wire.Frame{Type: "result", ID: frame.ID, Error: &model.ToolError{Message: "sandbox call capacity exceeded"}}) != nil {
					return nil, fmt.Errorf("sandbox transport failed")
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
				var data json.RawMessage
				if callErr == nil {
					child := tool.Context{Context: ctx, CallID: id, Agent: c.Agent.Clone(), Files: c.Files, IDs: ids}
					data, callErr = e.registry.Invoke(child, model.NewToolCall(model.ToolCallInput{ID: id, Name: frame.Name, Arguments: frame.Arguments}))
				}
				if len(data) > wire.MaxPayload {
					data = nil
					callErr = fmt.Errorf("tool result exceeds sandbox limit")
				}
				response.Data = data
				if callErr != nil {
					response.Error = &model.ToolError{Message: callErr.Error()}
				}
				if writer.Write(response) != nil {
					cancel()
				}
			})
		default:
			return nil, fmt.Errorf("invalid sandbox message")
		}
	}
}
