package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

type unreadablePromptInput struct{}

func (unreadablePromptInput) Read([]byte) (int, error) { panic("explicit prompt must not read stdin") }

func TestHeadlessPromptSources(t *testing.T) {
	for _, tc := range []struct {
		name        string
		args        []string
		input, want string
		json        bool
	}{
		{name: "short", args: []string{"-p", "short task"}, want: "short task"},
		{name: "long", args: []string{"--prompt", "long task"}, want: "long task"},
		{name: "stdin", input: "piped task\n", want: "piped task\n"},
		{name: "json stdin", args: []string{"--json"}, input: "json task", want: "json task", json: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\n")
			calls := 0
			useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
				return fakeModel(func(_ context.Context, r model.Request) (model.Response, error) {
					calls++
					if calls != 1 || r.Messages().Len() != 1 || r.Messages().At(0).Text() != tc.want {
						t.Errorf("unexpected request: calls=%d messages=%v", calls, r.Messages())
					}

					if !strings.Contains(r.SystemPrompt(), code.DefaultSystemPrompt) {
						t.Errorf("default prompt: %s", r.SystemPrompt())
					}
					return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
				}), nil
			}})
			var out, diagnostics bytes.Buffer
			input := io.Reader(strings.NewReader(tc.input))
			if tc.want != tc.input {
				input = unreadablePromptInput{}
			}
			if err := run(t.Context(), tc.args, input, &out, &diagnostics); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatalf("calls=%d", calls)
			}
			if tc.json {
				var result sdk.TaskResult
				if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Text != "done" {
					t.Fatalf("JSON=%s error=%v", out.String(), err)
				}
			} else if out.String() != "done\n" {
				t.Fatalf("stdout=%q", out.String())
			}
			for _, sensitive := range []string{strings.TrimSpace(tc.want), "You are Zenloop", `"done"`} {
				if strings.Contains(diagnostics.String(), sensitive) {
					t.Errorf("default diagnostics leaked content %q", sensitive)
				}
			}
			completed := map[string]int{}
			decoder := json.NewDecoder(&diagnostics)
			for {
				var record struct {
					Kind string `json:"kind"`
					Data struct {
						Operation struct {
							Kind string `json:"kind"`
						} `json:"operation"`
						Context struct {
							TraceID string `json:"trace_id"`
							SpanID  string `json:"span_id"`
						} `json:"context"`
						Result struct {
							Outcome string `json:"outcome"`
						} `json:"result"`
					} `json:"data"`
				}
				if err := decoder.Decode(&record); err == io.EOF {
					break
				} else if err != nil {
					t.Fatalf("invalid JSON diagnostic: %v", err)
				}
				if record.Kind == "span.completed" {
					completed[record.Data.Operation.Kind]++
					if record.Data.Context.TraceID == "" || record.Data.Context.SpanID == "" || record.Data.Result.Outcome != "success" {
						t.Errorf("incomplete successful span diagnostic: %+v", record)
					}
				}
			}
			if completed["task"] != 1 || completed["model"] != 1 {
				t.Fatalf("completed diagnostic spans=%v", completed)
			}
		})
	}
}

func TestHeadlessRejectsInvalidInputBeforeSession(t *testing.T) {
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) { t.Fatal("invalid input created model"); return nil, nil }})
	for _, tc := range []struct {
		args []string
		want string
	}{
		{args: []string{"-p", " "}, want: "prompt cannot be empty"},
		{args: []string{"-p="}, want: "prompt cannot be empty"},
		{args: []string{"--prompt="}, want: "prompt cannot be empty"},
		{args: []string{"run", "-p", "task"}, want: "exactly one of agent, team, workflow, or file"},
		{args: []string{"some task"}, want: "zlc --help"},
		{args: []string{"-p", "task", "trailing"}, want: "unexpected arguments"},
		{args: []string{"--json", "some task"}, want: "unexpected arguments"},
		{args: []string{"--unknown"}, want: "flag provided but not defined"},
	} {
		var out, diagnostics bytes.Buffer
		err := run(t.Context(), tc.args, unreadablePromptInput{}, &out, &diagnostics)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("args=%v err=%v", tc.args, err)
		}
		if out.Len() != 0 {
			t.Errorf("unexpected stdout: %s", out.String())
		}
	}
	var out, diagnostics bytes.Buffer
	if err := run(t.Context(), nil, strings.NewReader(" \n"), &out, &diagnostics); err == nil || !strings.Contains(err.Error(), "prompt cannot be empty") {
		t.Fatalf("empty pipe: %v", err)
	}
}

func TestHeadlessConfiguredSystemPrompt(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\nsystem_prompt: Custom project guidance\n")
	calls := 0
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		return fakeModel(func(_ context.Context, r model.Request) (model.Response, error) {
			calls++
			if calls != 1 || !strings.Contains(r.SystemPrompt(), "Custom project guidance") || strings.Contains(r.SystemPrompt(), "You are Zenloop") {
				t.Errorf("configured prompt overwritten: %q", r.SystemPrompt())
			}
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
		}), nil
	}})
	var out, diagnostics bytes.Buffer
	if err := run(t.Context(), []string{"--cwd", dir, "-p", "task"}, unreadablePromptInput{}, &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}
}
