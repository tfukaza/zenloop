package openai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// BenchmarkOpenAIRequests includes the real adapter and deterministic transport,
// excluding model inference and socket scheduling from the encoder comparison.
func BenchmarkOpenAIRequests(b *testing.B) {
	for _, largeReasoning := range []bool{false, true} {
		b.Run(fmt.Sprintf("reasoning_options=%t", largeReasoning), func(b *testing.B) {
			const rounds = 50
			ctx := context.Background()
			seeding, seed := true, 0
			options := openai.Options{}
			effort := ""
			cipher := ""
			if largeReasoning {
				effort = "high"
				cipher = strings.Repeat("a", 128*1024)
				options.Reasoning = &openai.ReasoningOptions{Summary: "auto"}
				options.Text = &openai.TextOptions{Verbosity: "low"}
				options.ExtraBody = map[string]json.RawMessage{"reasoning": json.RawMessage(`{"future":true}`)}
			}
			client := &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				if r.URL.Host != "benchmark.invalid" || r.URL.Path != "/v1/responses" || r.Method != http.MethodPost {
					return nil, fmt.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return nil, err
				}
				reply := completeReply
				if seeding {
					reasoning := ""
					if seed == 0 && largeReasoning {
						reasoning = fmt.Sprintf(`{"type":"reasoning","id":"reasoning","summary":[],"encrypted_content":%q},`, cipher)
					}
					reply = fmt.Sprintf(`{"id":"seed","status":"completed","output":[%s{"type":"function_call","call_id":"call-%d","name":"echo","arguments":"{}","status":"completed"}]}`, reasoning, seed)
					seed++
				}
				return requestReply(r, http.StatusOK, reply), nil
			})}
			m, err := bindOpenAIModel(openai.ClientConfig{Connection: testConnection(b, "fake"), BaseURL: "https://benchmark.invalid/v1", HTTPClient: client}, openai.ModelConfig{Model: "fake", Options: options, ReasoningEffort: effort})
			if err != nil {
				b.Fatal(err)
			}
			req := model.RequestInput{SystemPrompt: "Benchmark complete supported OpenAI input.", Tools: []model.ToolDefinition{testToolDefinition(model.ToolDefinitionInput{Name: "echo", Description: "Echo.", Parameters: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}})}}
			for i := range rounds {
				user := model.NewMessage(model.MessageInput{Role: model.User, Text: strings.Repeat("x", 256)})
				out, err := m.Generate(ctx, model.NewRequest(model.RequestInput{Messages: []model.Message{user}}))
				if err != nil || out.StopReason != model.ToolCalls || out.Message.ToolCalls().Len() != 1 {
					b.Fatalf("seed %d: %+v %v", i, out, err)
				}
				req.Messages = append(req.Messages, user, out.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: fmt.Sprintf("call-%d", i), Name: "echo", Data: tool.Text(strings.Repeat("y",
					4096)),
				})}}))
			}
			req.Messages = append(req.Messages, model.NewMessage(model.MessageInput{Role: model.User, Text: "finish"}))
			seeding = false
			frozen := model.NewRequest(req)
			b.ReportAllocs()
			for b.Loop() {
				out, err := m.Generate(ctx, frozen)
				if err != nil || out.StopReason != model.Complete {
					b.Fatalf("generate: %+v %v", out, err)
				}
			}
		})
	}
}

// BenchmarkOpenAIContext4MiB measures one generation with a fixed large input.
// The deterministic transport drains requests without decoding them while timed.
func BenchmarkOpenAIContext4MiB(b *testing.B) {
	text := strings.Repeat("x", 4<<20)
	validate := true
	m := newResponseModel(b, &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
			return nil, fmt.Errorf("unexpected endpoint")
		}
		if validate {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			if err := validateSingleUserRequest(body, text); err != nil {
				return nil, err
			}
		} else if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return nil, err
		}
		return requestReply(r, http.StatusOK, completeReply), nil
	})})
	req := model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: text})}}
	if _, err := m.Generate(context.Background(), model.NewRequest(req)); err != nil {
		b.Fatal(err)
	}
	validate = false
	frozen := model.NewRequest(req)
	b.ReportAllocs()
	for b.Loop() {
		out, err := m.Generate(context.Background(), frozen)
		if err != nil || out.StopReason != model.Complete {
			b.Fatalf("generate: %+v %v", out, err)
		}
	}
}
