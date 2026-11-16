package anthropic_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
)

func TestNativeArgumentsRemainIndependentOfPublicProjection(t *testing.T) {
	const native = `[{"type":"thinking","thinking":"","signature":"opaque","future":{"integer":9007199254740993}},{"type":"redacted_thinking","data":"secret"},{"type":"tool_use","id":"call","name":"echo","input":{"integer":9007199254740993,"decimal":1.2300e+09},"future":true}]`
	requests := 0
	m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(t, "test"), BaseURL: "https://test.invalid/prefix/", HTTPClient: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		requests++
		if r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("Anthropic-Version") != "2026-10-21" {
			return nil, fmt.Errorf("authentication or API version missing")
		}
		var body struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
			MaxTokens   *int     `json:"max_tokens"`
			Temperature *float64 `json:"temperature"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		if requests > 1 {
			if len(body.Messages) != 3 || !bytes.Equal(body.Messages[1].Content, []byte(native)) {
				return nil, fmt.Errorf("native replay changed: %s", body.Messages[1].Content)
			}
		}
		if requests == 3 {
			if r.URL.Path != "/prefix/v1/messages/count_tokens" || body.MaxTokens != nil || body.Temperature != nil {
				return nil, fmt.Errorf("counting endpoint/options changed")
			}
			return reply(r, `{"input_tokens":42}`), nil
		}
		if r.URL.Path != "/prefix/v1/messages" || body.MaxTokens == nil || *body.MaxTokens != 4096 || body.Temperature == nil || *body.Temperature != 0 {
			return nil, fmt.Errorf("generation fields changed")
		}
		return reply(r, `{"id":"reported","model":"reported-model","stop_reason":"tool_use","content":`+native+`,"usage":{"input_tokens":3,"output_tokens":2}}`), nil
	})}}, anthropic.ModelConfig{Model: "configured", Options: anthropic.Options{Temperature: new(float64)}})
	if err != nil {
		t.Fatal(err)
	}
	req := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})}})
	out, err := m.Generate(context.Background(), req)
	if err != nil || out.Message.ToolCalls().Len() != 1 {
		t.Fatalf("first: %+v %v", out, err)
	}
	if out.Message.ToolCalls().At(0).Arguments().String() != `{"integer":9007199254740993,"decimal":1.2300e+09}` {
		t.Fatal("argument precision changed")
	}
	out.Message.ToolCalls().At(0).Input().Arguments[0] = '['
	{
		input := req.Input()
		input.Messages = append(input.Messages, out.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "echo", Data: json.RawMessage("{\"text\":\"result\"}")})}}))
		req = model.NewRequest(input)
	}
	if _, err = m.Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	count, err := m.CountInputTokens(context.Background(), req)
	if err != nil || count.Tokens != 42 || requests != 3 {
		t.Fatalf("count: %+v %v requests=%d", count, err, requests)
	}
}

func TestOptionalUsageAndDiagnosticValues(t *testing.T) {
	for _, tc := range []struct {
		name, usage  string
		known        bool
		input, total int64
		read, write  *int64
	}{
		{name: "missing", usage: `{}`},
		{name: "explicit zero", usage: `{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`, known: true, read: new(int64), write: new(int64)},
		{name: "cache normalized", usage: `{"input_tokens":3,"output_tokens":2,"cache_read_input_tokens":7,"cache_creation_input_tokens":11}`, known: true, input: 21, total: 23, read: new(int64(7)), write: new(int64(11))},
		{name: "null details", usage: `{"input_tokens":3,"output_tokens":2,"cache_read_input_tokens":null,"cache_creation_input_tokens":null}`, known: true, input: 3, total: 5},
		{name: "invalid details stay absent", usage: `{"input_tokens":3,"cache_read_input_tokens":"7","cache_creation_input_tokens":1.0}`, input: 3, total: 3},
		{name: "invalid input stays unknown", usage: `{"input_tokens":true,"output_tokens":2}`, total: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := bindAnthropicModel(anthropic.ClientConfig{Connection: testConnection(t, "test"), HTTPClient: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				_, err := io.Copy(io.Discard, r.Body)
				if err != nil {
					return nil, err
				}
				return reply(r, `{"id":123,"model":true,"service_tier":false,"input_transformations":null,"stop_reason":"end_turn","content":[],"usage":`+tc.usage+`}`), nil
			})}}, anthropic.ModelConfig{Model: "configured"})
			if err != nil {
				t.Fatal(err)
			}
			out, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})}}))
			if err != nil {
				t.Fatal(err)
			}
			if (out.InputTokenCount != nil) != tc.known || out.Usage.InputTokens != tc.input || out.Usage.TotalTokens != tc.total || !reflect.DeepEqual(out.Usage.CachedInputTokens, tc.read) || !reflect.DeepEqual(out.Usage.CacheWriteTokens, tc.write) {
				t.Fatalf("usage: %+v count=%+v", out.Usage, out.InputTokenCount)
			}
			if out.Metadata.ResponseID != "" || out.Metadata.Model != "" || out.Metadata.ServiceTier != "" || string(out.Metadata.InputTransformations) != "null" {
				t.Fatalf("metadata: %+v", out.Metadata)
			}
		})
	}
}
