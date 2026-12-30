package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
)

func request(t *testing.T, message model.Message) model.Request {
	t.Helper()
	registry, err := tool.NewRegistry([]tool.Tool{filetools.ReadFile{}, filetools.WriteFile{}, shell.Shell{}})
	if err != nil {
		t.Fatal(err)
	}
	defs, err := registry.ResolveDefinitions(tool.DescriptionContext{Context: t.Context()})
	if err != nil {
		t.Fatal(err)
	}
	return model.NewRequest(model.RequestInput{Messages: []model.Message{message}, Tools: defs})
}

func toolResult(name string, data string) model.Message {
	return model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{Name: name, Data: json.RawMessage(data)})}})
}

func TestScriptChecksEveryToolResult(t *testing.T) {
	scripted := &demoModel{token: "unique-token"}
	cases := []struct {
		message model.Message
		call    string
	}{
		{model.NewMessage(model.MessageInput{Role: model.User, Text: "verify"}), "write"},
		{toolResult("write", `{"bytes_written":13}`), "bash"},
		{toolResult("bash", `{"stdout":"worker-boundary-ok\n","stderr":"","exit_code":0,"stdout_truncated":false,"stderr_truncated":false}`), "read"},
		{toolResult("read", `{"text":"1: unique-token\n2: shell-ok\n","truncated":false}`), ""},
	}
	for _, test := range cases {
		response, err := scripted.Generate(t.Context(), request(t, test.message))
		if err != nil {
			t.Fatal(err)
		}
		if test.call == "" {
			if response.StopReason != model.Complete || response.Message.Text() == "" {
				t.Fatal("missing final answer")
			}
			continue
		}
		if response.StopReason != model.ToolCalls || response.Message.ToolCalls().Len() != 1 || response.Message.ToolCalls().At(0).Name() != test.call {
			t.Fatalf("unexpected call: %+v", response)
		}
	}
	if _, err := scripted.Generate(t.Context(), request(t, cases[3].message)); err == nil {
		t.Fatal("extra model request accepted")
	}
}

func TestScriptRejectsFalseBoundaryEvidence(t *testing.T) {
	for _, test := range []struct {
		step    int
		message model.Message
	}{
		{1, toolResult("write", `{"bytes_written":0}`)},
		{2, toolResult("bash", `{"stdout":"worker-boundary-ok\n","stderr":"","exit_code":1}`)},
		{2, toolResult("bash", `{"stdout":"other","stderr":"","exit_code":0}`)},
		{3, toolResult("read", `{"text":"wrong","truncated":false}`)},
	} {
		scripted := &demoModel{token: "unique-token", step: test.step}
		if _, err := scripted.Generate(context.Background(), request(t, test.message)); err == nil {
			t.Fatalf("false evidence accepted at step %d", test.step)
		}
	}
}
