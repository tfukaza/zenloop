package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestCLIStructuredOutput(t *testing.T) {
	for _, jsonMode := range []bool{false, true} {
		t.Run(map[bool]string{false: "text", true: "json"}[jsonMode], func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, "config.yaml", "tools: []\ncompaction: {enabled: false}\noutput_schema: {type: object, properties: {answer: {type: integer}}, required: [answer]}\n")
			calls := 0
			useFactories(t, map[string]func(providerOptions) (model.Model, error){"fake": func(providerOptions) (model.Model, error) {
				return fakeModel(func(_ context.Context, req model.Request) (model.Response, error) {
					calls++
					if calls != 1 || req.Tools().Len() != 1 || req.Tools().At(0).Name() != "submit_result" {
						return model.Response{}, errors.New("unexpected CLI request")
					}
					return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "result", Name: "submit_result", Arguments: json.RawMessage(`{"answer":9007199254740993}`)})}})}, nil
				}), nil
			}})
			args := []string{"--cwd", dir, "--model", "test", "--prompt", "question"}
			if jsonMode {
				args = append(args, "--json")
			}
			var out, diag bytes.Buffer
			if err := run(t.Context(), args, strings.NewReader(""), &out, &diag); err != nil {
				t.Fatal(err)
			}
			const want = `{"answer":9007199254740993}`
			if jsonMode {
				var r sdk.TaskResult
				if err := json.Unmarshal(out.Bytes(), &r); err != nil {
					t.Fatal(err)
				}
				if string(r.Output) != want || r.Text != want || r.StopReason != model.Complete {
					t.Fatalf("CLI result: %s", out.String())
				}
			} else if strings.TrimSpace(out.String()) != want {
				t.Fatalf("CLI text: %s", out.String())
			}
		})
	}
}
