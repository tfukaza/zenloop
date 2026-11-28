package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

type taskEndWriter struct {
	once sync.Once
	done chan struct{}
}

func (w *taskEndWriter) Write(data []byte) (int, error) {
	var record struct {
		Kind string `json:"kind"`
		Data struct {
			Operation struct {
				Kind string `json:"kind"`
			} `json:"operation"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return 0, fmt.Errorf("decode task completion diagnostic: %w", err)
	}
	if record.Kind == "span.completed" && record.Data.Operation.Kind == "task" {
		w.once.Do(func() { close(w.done) })
	}
	return len(data), nil
}

func TestCLIWaitsForBackgroundAndAggregatesChildTasks(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: root}\nsubagents: [reviewer]\n")
	writeHarnessFile(t, dir, "agents/reviewer.md", "---\nname: reviewer\ndescription: Reviews code\nmodel: {id: child}\nsubagents: []\ntools: []\n---\n")
	childRelease := make(chan struct{})
	defer func() {
		select {
		case <-childRelease:
		default:
			close(childRelease)
		}
	}()
	var rootCalls, childCalls atomic.Int32
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(options providerOptions) (model.Model, error) {
		if options.model == "child" {
			return fakeModel(func(c context.Context, _ model.Request) (model.Response, error) {
				childCalls.Add(1)
				select {
				case <-childRelease:
				case <-c.Done():
					return model.Response{}, c.Err()
				}
				return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "child done"}), StopReason: model.Complete, Usage: model.Usage{InputTokens: 7, OutputTokens: 11, TotalTokens: 18}}, nil
			}), nil
		}
		return fakeModel(func(_ context.Context, request model.Request) (model.Response, error) {
			n := rootCalls.Add(1)
			response := model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant}), StopReason: model.Complete, Usage: model.Usage{InputTokens: 2, OutputTokens: 3, TotalTokens: 5}}
			if n == 1 {
				args, _ := json.Marshal(map[string]any{"command": "while ! test -f release; do sleep 0.01; done; printf 'test done'", "background": true})
				response.StopReason = model.ToolCalls
				message := response.Message.Input()
				message.ToolCalls = []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "tests", Name: "bash", Arguments: args}), model.NewToolCall(model.ToolCallInput{ID: "review", Name: "spawn_agent", Arguments: json.RawMessage(`{"name":"reviewer","instruction":"Review the change"}`)})}
				response.Message = model.NewMessage(message)
				return response, nil
			}
			text := ""
			for _, message := range request.Messages().All() {
				if message.Role() == model.User {
					text += message.Text()
				}
			}
			message := response.Message.Input()
			message.Text = "preliminary"
			if strings.Contains(string(text), "test done") && strings.Contains(string(text), "child done") {
				message.Text = "final answer"
			}
			response.Message = model.NewMessage(message)
			return response, nil
		}), nil
	}})
	var stdout bytes.Buffer
	events := &taskEndWriter{done: make(chan struct{})}
	finished := make(chan error, 1)
	go func() {
		finished <- run(ctx, []string{"--cwd", dir, "--prompt", "test and review", "--json", "--verbose", "--max-background-tools", "1", "--max-subagent-tasks", "1"}, strings.NewReader(""), &stdout, events)
	}()
	select {
	case <-events.done:
	case <-ctx.Done():
		t.Fatal("parent task never completed")
	}
	select {
	case err := <-finished:
		t.Fatalf("CLI returned while background work was blocked: %v", err)
	default:
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), []byte("go"), 0600); err != nil {
		t.Fatal(err)
	}
	close(childRelease)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("CLI did not settle background work")
	}
	var result sdk.TaskResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	calls := int(rootCalls.Load())
	if result.Text != "final answer" || childCalls.Load() != 1 || result.ModelCalls != calls+1 || result.ToolCalls != 2 || result.Usage.InputTokens != int64(calls*2+7) || result.Usage.TotalTokens != int64(calls*5+18) {
		t.Fatalf("aggregate: %+v rootcalls=%d childcalls=%d", result, calls, childCalls.Load())
	}
}

func TestCLIRejectsInvalidWorkLimits(t *testing.T) {
	for _, name := range []string{"--max-background-tools", "--max-subagent-tasks"} {
		t.Run(name, func(t *testing.T) {
			var out, errout bytes.Buffer
			err := run(t.Context(), []string{name, "-1", "--prompt", "unused"}, strings.NewReader(""), &out, &errout)
			if err == nil || !strings.Contains(fmt.Sprint(err), "positive") {
				t.Fatalf("invalid limit: %v", err)
			}
		})
	}
}
