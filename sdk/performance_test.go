package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func benchmarkRequest(turns int) model.Request {
	request := model.RequestInput{SystemPrompt: "Benchmark harness overhead."}
	for i := range turns {
		id := fmt.Sprintf("call-%d", i)
		request.Messages = append(request.Messages,
			model.NewMessage(model.MessageInput{Role: model.User, Text: strings.Repeat("question ", 64)}),
			model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: id, Name: "echo", Arguments: json.RawMessage(`{"value":"` + strings.Repeat("x", 512) + `"}`)})}}),
			model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: id, Name: "echo", Data: tool.Text(strings.
				Repeat("result ",
					64)),
			})}}),
		)
	}
	for i := range 8 {
		definition, err := model.NewToolDefinition(model.ToolDefinitionInput{Name: fmt.Sprintf("tool_%d", i), Parameters: map[string]any{
			"type": "object", "required": []any{"value"},
			"properties": map[string]any{"value": map[string]any{"type": "string", "enum": []any{"first", "second"}}},
		}, OutputSchema: tool.TextSchema(),
		})
		if err != nil {
			panic(err)
		}
		request.Tools = append(request.Tools, definition)
	}
	return model.NewRequest(request)
}

func BenchmarkContextValidation(b *testing.B) {
	for _, turns := range []int{10, 100, 1000} {
		b.Run(fmt.Sprintf("turns=%d", turns), func(b *testing.B) {
			var list messageList
			for _, message := range benchmarkRequest(turns).Messages().All() {
				list.appendMessage(message)
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := list.validate(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkPreparedRequest(b *testing.B) {
	for _, turns := range []int{10, 100, 1000} {
		b.Run(fmt.Sprintf("turns=%d", turns), func(b *testing.B) {
			request := benchmarkRequest(turns)
			b.ReportAllocs()
			for b.Loop() {
				prepared, err := model.NewPreparedRequest(transcriptModel{}, request)
				if err != nil {
					b.Fatal(err)
				}
				prepared.Request()
			}
		})
	}
}

func BenchmarkTranscriptAppend(b *testing.B) {
	dir := b.TempDir()
	payload := strings.Repeat("original content ", 64)
	var loggedBytes int64
	b.ReportAllocs()
	for b.Loop() {
		session, err := NewSession(context.Background(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{TranscriptDir: dir})
		if err != nil {
			b.Fatal(err)
		}
		err = session.EditContext(context.Background(), func(ctx ContextEditContext) error {
			editor := ctx.Editor
			for range 100 {
				if _, err := editor.AppendUser(payload); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			b.Fatal(err)
		}
		if err := session.Close(context.Background()); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		info, err := os.Stat(filepath.Join(dir, session.ID(), session.ID()+".jsonl"))
		if err != nil {
			b.Fatal(err)
		}
		loggedBytes += info.Size()
		if err := os.RemoveAll(filepath.Join(dir, session.ID())); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(loggedBytes)/float64(b.N), "log-B/op")
}

func BenchmarkHarnessRounds(b *testing.B) {
	for _, logging := range []bool{false, true} {
		b.Run(fmt.Sprintf("logging=%t", logging), func(b *testing.B) {
			dir := ""
			if logging {
				dir = b.TempDir()
			}
			var loggedBytes int64
			b.ReportAllocs()
			for b.Loop() {
				session, err := NewSession(context.Background(), &Agent{Parameters: agentctx.AgentParameters{Model: transcriptModel{}}}, SessionConfig{TranscriptDir: dir})
				if err != nil {
					b.Fatal(err)
				}
				for range 10 {
					run, err := session.StartRunForTest(UserMessage{Text: "benchmark question"})
					if err != nil {
						b.Fatal(err)
					}
					if _, err := run.Wait(context.Background()); err != nil {
						b.Fatal(err)
					}
				}
				if err := session.Close(context.Background()); err != nil {
					b.Fatal(err)
				}
				if logging {
					b.StopTimer()
					info, err := os.Stat(filepath.Join(dir, session.ID(), session.ID()+".jsonl"))
					if err != nil {
						b.Fatal(err)
					}
					loggedBytes += info.Size()
					if err := os.RemoveAll(filepath.Join(dir, session.ID())); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
			}
			if logging {
				b.ReportMetric(float64(loggedBytes)/float64(b.N), "log-B/op")
			}
		})
	}
}

func BenchmarkMessageSnapshots(b *testing.B) {
	for _, turns := range []int{10, 1000} {
		var list messageList
		for _, message := range benchmarkRequest(turns).Messages().All() {
			list.appendMessage(message)
		}
		b.Run(fmt.Sprintf("request/turns=%d", turns), func(b *testing.B) {
			var snapshotMessages []model.Message
			b.ReportAllocs()
			for b.Loop() {
				snapshotMessages = list.messages()
			}
			runtime.KeepAlive(snapshotMessages)
		})
		b.Run(fmt.Sprintf("history/turns=%d", turns), func(b *testing.B) {
			var snapshotMessages []model.Message
			b.ReportAllocs()
			for b.Loop() {
				snapshotMessages = list.messages()
			}
			runtime.KeepAlive(snapshotMessages)
		})
		b.Run(fmt.Sprintf("window/turns=%d", turns), func(b *testing.B) {
			var snapshotWindow ContextWindow
			b.ReportAllocs()
			for b.Loop() {
				snapshotWindow = list.snapshot()
			}
			runtime.KeepAlive(snapshotWindow)
		})
	}
}
