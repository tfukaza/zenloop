package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestCLIRetainsDisposableAgentResults(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, "config.yaml", "model: {client: fake, id: test}\ntools: []\ndelete_on_task_end: true\n")
	useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
		return fakeModel(func(context.Context, model.Request) (model.Response, error) {
			return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "disposable answer"}), StopReason: model.Complete, Usage: model.Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5}}, nil
		}), nil
	}})
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), []string{"--cwd", dir, "--prompt", "go", "--json"}, &bytes.Buffer{}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v; %s", err, stderr.String())
	}
	var result sdk.TaskResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Text != "disposable answer" || result.ModelCalls != 1 || result.Usage.TotalTokens != 5 {
		t.Fatalf("lost deleted agent result: %+v", result)
	}
}
