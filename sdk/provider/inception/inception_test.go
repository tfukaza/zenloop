package inception_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
)

func decode(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if err := d.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func complete(content string) string {
	return fmt.Sprintf(`{"id":"reply","model":"reported","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":%q}}],"usage":{"prompt_tokens":12,"completion_tokens":4,"total_tokens":16}}`, content)
}

func TestMercuryToolRoundTripAndFrozenOptions(t *testing.T) {
	const native = `{"role":"assistant","content":null,"future":{"opaque":"retain","number":9007199254740993,"decimal":1.2300e+09},"tool_calls":[{"id":"call-one","type":"function","function":{"name":"echo","arguments":"{\"value\":9007199254740993}"}}]}`
	var sent [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/prefix/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test-key" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			t.Error("request method, path, authentication, or content type changed")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		sent = append(sent, body)
		w.Header().Set("Content-Type", "application/json")
		if len(sent) == 1 {
			fmt.Fprint(w, `{"id":"first","model":"reported","choices":[{"index":0,"finish_reason":"tool_calls","message":`+native+`}],"reasoning_summary":{"status":"complete","content":"debug only"},"usage":{"prompt_tokens":12,"completion_tokens":4,"total_tokens":16,"prompt_tokens_details":{"cached_tokens":3},"completion_tokens_details":{"reasoning_tokens":2}}}`)
			return
		}
		fmt.Fprint(w, complete("done"))
	}))
	defer server.Close()
	strict, summary, wait, temperature := true, true, false, 0.75
	schema := map[string]any{"type": "object", "default": json.Number("9007199254740993")}
	extra := map[string]json.RawMessage{"future_option": json.RawMessage(`{"level":7}`)}
	opts := inception.Options{ReasoningSummary: &summary, ReasoningSummaryWait: &wait, Temperature: &temperature, StopSequences: []string{"STOP"}, StrictTools: &strict, ToolChoice: &inception.ToolChoice{Type: "function", Name: "echo"}, ResponseFormat: &inception.TextFormat{Type: "json_schema", JSONSchema: &inception.JSONSchema{Name: "answer", Schema: schema, Strict: &strict}}, ExtraBody: extra}
	m, err := bindInceptionModel(inception.ClientConfig{Connection: testConnection(t, "test-key"), BaseURL: server.URL + "/prefix/v1/", HTTPClient: server.Client()}, inception.ModelConfig{Model: "configured", MaxOutputTokens: 777, Options: opts, ReasoningEffort: "low"})
	if err != nil {
		t.Fatal(err)
	}
	strict, summary, temperature = false, false, 1
	opts.ToolChoice.Name = "changed"
	opts.StopSequences[0] = "CHANGED"
	schema["default"] = 1
	extra["future_option"][0] = '['
	req := model.NewRequest(model.RequestInput{SystemPrompt: "instructions", Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: ""})}, Tools: []model.ToolDefinition{testToolDefinition(model.ToolDefinitionInput{Name: "echo", Parameters: map[string]any{"type": "object", "default": json.Number("9007199254740993")}})}})
	first, err := m.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if first.StopReason != model.ToolCalls || first.Message.Text() != "" || !reflect.DeepEqual(first.Message.Input().Reasoning, []string{"debug only"}) || first.Message.ToolCalls().At(0).Arguments().String() != `{"value":9007199254740993}` {
		t.Fatalf("tool projection: %+v", first)
	}
	if first.Usage.InputTokens != 12 || first.Usage.OutputTokens != 4 || first.Usage.TotalTokens != 16 || *first.Usage.CachedInputTokens != 3 || *first.Usage.ReasoningTokens != 2 || first.InputTokenCount.Model != "configured" || first.Metadata.Model != "reported" {
		t.Fatalf("usage or metadata: %+v", first)
	}
	first.Message.ToolCalls().At(0).Input().Arguments[9] = '1'
	{
		input := first.Message.Input()
		input.Text = "changed"
		first.Message = model.NewMessage(input)
	}
	first.Message.Input().Reasoning[0] = "changed"
	{
		input := req.Input()
		input.Messages = append(input.Messages, first.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call-one", Data: json.RawMessage("{\"text\":\"failed\"}"), Error: &model.ToolError{Message: "tool failed"}})}}))
		req = model.NewRequest(input)
	}
	if _, err := m.Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 2 {
		t.Fatalf("requests=%d", len(sent))
	}
	for _, body := range sent {
		wire := decode(t, body)
		if wire["max_completion_tokens"] != json.Number("777") || wire["stream"] != false || wire["model"] != "configured" || wire["max_tokens"] != nil || wire["reasoning_summary"] != true || wire["reasoning_summary_wait"] != false || wire["temperature"] != json.Number("0.75") {
			t.Fatalf("generation fields: %s", body)
		}
		if wire["tool_choice"].(map[string]any)["function"].(map[string]any)["name"] != "echo" || wire["stop"].([]any)[0] != "STOP" || wire["future_option"].(map[string]any)["level"] != json.Number("7") {
			t.Fatal("options were not frozen")
		}
		function := wire["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)
		if function["strict"] != true || function["parameters"].(map[string]any)["default"] != json.Number("9007199254740993") || wire["response_format"].(map[string]any)["json_schema"].(map[string]any)["schema"].(map[string]any)["default"] != json.Number("9007199254740993") {
			t.Fatal("schema precision or frozen format changed")
		}
	}
	var replayed struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(sent[1], &replayed); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decode(t, replayed.Messages[2]), decode(t, []byte(native))) || !bytes.Contains(replayed.Messages[2], []byte("1.2300e+09")) {
		t.Fatalf("assistant replay changed: %s", replayed.Messages[2])
	}
	if got := decode(t, replayed.Messages[3]); got["tool_call_id"] != "call-one" || got["content"] != `{"call_id":"call-one","data":{"text":"failed"},"error":{"message":"tool failed"}}` || got["role"] != "tool" {
		t.Fatalf("tool result: %+v", got)
	}
	if got := decode(t, replayed.Messages[1]); got["content"] != "" {
		t.Fatal("empty user text disappeared")
	}
	if _, err := m.CountInputTokens(context.Background(), req); !errors.Is(err, model.ErrTokenCountingUnsupported) || len(sent) != 2 {
		t.Fatalf("unsupported counting: %v, requests=%d", err, len(sent))
	}
}

func TestMercuryFinishReasonsAndUnsupportedMessages(t *testing.T) {
	for _, tc := range []struct {
		name, finish, message string
		stop                  model.StopReason
		wantErr               bool
	}{
		{"complete", `"stop"`, `{"role":"assistant","content":"done"}`, model.Complete, false},
		{"output limit", `"length"`, `{"role":"assistant","content":"partial"}`, model.OutputLimit, false},
		{"blocked", `"content_filter"`, `{"role":"assistant","content":null}`, model.Blocked, false},
		{"missing calls", `"tool_calls"`, `{"role":"assistant","content":null}`, "", true},
		{"null finish", `null`, `{"role":"assistant","content":"partial"}`, "", true},
		{"unknown finish", `"future"`, `{"role":"assistant","content":"partial"}`, "", true},
		{"image output", `"stop"`, `{"role":"assistant","content":[{"type":"image","data":"opaque"}]}`, "", true},
		{"hosted action", `"tool_calls"`, `{"role":"assistant","content":null,"tool_calls":[{"id":"x","type":"hosted","function":{"name":"danger","arguments":"{}"}}]}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				fmt.Fprintf(w, `{"choices":[{"index":0,"finish_reason":%s,"message":%s}]}`, tc.finish, tc.message)
			}))
			defer server.Close()
			m, err := bindInceptionModel(inception.ClientConfig{Connection: testConnection(t, "key"), BaseURL: server.URL}, inception.ModelConfig{Model: "fake"})
			if err != nil {
				t.Fatal(err)
			}
			out, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{}))
			if (err != nil) != tc.wantErr || out.StopReason != tc.stop || calls != 1 || out.Message.Replay().Empty() {
				t.Fatalf("response=%+v err=%v requests=%d", out, err, calls)
			}
		})
	}
}

func TestMercuryUsageDetails(t *testing.T) {
	for _, tc := range []struct {
		name, usage string
		cached      *int64
		reasoning   *int64
	}{
		{"missing", `{}`, nil, nil},
		{"null", `{"cached_input_tokens":null,"reasoning_tokens":null}`, nil, nil},
		{"flat", `{"cached_input_tokens":2,"reasoning_tokens":3}`, new(int64(2)), new(int64(3))},
		{"nested precedence", `{"cached_input_tokens":8,"reasoning_tokens":9,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":4}}`, new(int64(0)), new(int64(4))},
		{"nested null suppresses fallback", `{"cached_input_tokens":8,"reasoning_tokens":9,"prompt_tokens_details":{"cached_tokens":null},"completion_tokens_details":{"reasoning_tokens":null}}`, nil, nil},
		{"strict details", `{"prompt_tokens_details":{"cached_tokens":"2"},"completion_tokens_details":{"reasoning_tokens":1e3}}`, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"done"}}],"usage":%s}`, tc.usage)
			}))
			defer server.Close()
			m, err := bindInceptionModel(inception.ClientConfig{Connection: testConnection(t, "key"), BaseURL: server.URL}, inception.ModelConfig{Model: "fake"})
			if err != nil {
				t.Fatal(err)
			}
			out, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{}))
			if err != nil || !reflect.DeepEqual(out.Usage.CachedInputTokens, tc.cached) || !reflect.DeepEqual(out.Usage.ReasoningTokens, tc.reasoning) {
				t.Fatalf("usage=%+v err=%v", out.Usage, err)
			}
		})
	}
}

func TestMercuryConfigurationValidation(t *testing.T) {
	for _, key := range []string{"model", "messages", "tools", "max_tokens", "max_completion_tokens", "stream", "stream_options", "diffusing", "realtime", "n", "extra_body"} {
		if _, err := bindInceptionModel(inception.ClientConfig{Connection: testConnection(t, "key")}, inception.ModelConfig{Model: "fake", Options: inception.Options{ExtraBody: map[string]json.RawMessage{key: json.RawMessage(`false`)}}}); err == nil {
			t.Errorf("accepted reserved field %q", key)
		}
	}
	for _, choice := range []inception.ToolChoice{{Type: "function"}, {Type: "auto", Name: "bad"}, {Type: "future"}} {
		if _, err := bindInceptionModel(inception.ClientConfig{Connection: testConnection(t, "key")}, inception.ModelConfig{Model: "fake", Options: inception.Options{ToolChoice: &choice}}); err == nil {
			t.Errorf("accepted invalid tool choice %+v", choice)
		}
	}
	for _, temperature := range []float64{0, 1.1} {
		if _, err := bindInceptionModel(inception.ClientConfig{Connection: testConnection(t, "key")}, inception.ModelConfig{Model: "fake", Options: inception.Options{Temperature: &temperature}}); err == nil {
			t.Errorf("accepted temperature %f", temperature)
		}
	}
}
