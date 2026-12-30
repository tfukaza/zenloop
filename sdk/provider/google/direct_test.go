package google_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
)

func TestNativeReplayOwnsPreciseArguments(t *testing.T) {
	thought := json.RawMessage(`{"type":"thought","signature":"opaque","summary":[{"type":"text","text":"inspection"}],"future":{"integer":9007199254740993,"decimal":1.2300e+09,"blank":""}}`)
	call := json.RawMessage(`{"type":"function_call","id":"call","name":"echo","arguments":{"integer":9007199254740993,"decimal":1.2300e+09}}`)
	captured := make(chan []json.RawMessage, 1)
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests > 2 {
			http.Error(w, "unexpected request", http.StatusInternalServerError)
			return
		}
		if r.URL.Path != "/prefix/v1beta/interactions" || r.Header.Get("X-Goog-Api-Key") != "test" || r.Header.Get("Authorization") != "" {
			t.Errorf("endpoint or authentication changed")
		}
		var body struct {
			Input      []json.RawMessage `json:"input"`
			Store      bool              `json:"store"`
			Stream     bool              `json:"stream"`
			Generation struct {
				Max      int    `json:"max_output_tokens"`
				Thinking string `json:"thinking_level"`
			} `json:"generation_config"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Store || body.Stream || body.Generation.Max != 123 || body.Generation.Thinking != "low" {
			t.Error("stateless mode or configured generation fields changed")
		}
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			_, _ = fmt.Fprintf(w, `{"status":"requires_action","steps":[%s,%s]}`, thought, call)
		} else {
			captured <- body.Input
			_, _ = fmt.Fprint(w, `{"status":"completed","steps":[]}`)
		}
	}))
	defer server.Close()
	m, err := bindGoogleModel(google.ClientConfig{Connection: providertest.Connection(t, "test"), BaseURL: server.URL + "/prefix/"}, google.ModelConfig{Model: "configured", MaxOutputTokens: 123, Options: google.Options{}, ThinkingLevel: "low"})
	if err != nil {
		t.Fatal(err)
	}
	user := model.NewMessage(model.MessageInput{Role: model.User, Text: "hello"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := m.Generate(ctx, model.NewRequest(model.RequestInput{Messages: []model.Message{user}}))
	if err != nil || out.StopReason != model.ToolCalls || out.Message.ToolCalls().Len() != 1 || strings.Join(out.Message.Input().Reasoning, "") != "inspection" || out.Message.Text() != "" {
		t.Fatalf("projection: %+v %v", out, err)
	}
	if out.Message.ToolCalls().At(0).Arguments().String() != `{"integer":9007199254740993,"decimal":1.2300e+09}` {
		t.Fatalf("argument precision changed: %s", out.Message.ToolCalls().At(0).Arguments())
	}
	out.Message.ToolCalls().At(0).Input().Arguments[0] = '['
	out.Message.Input().Reasoning[0] = "changed"
	developer := model.NewMessage(model.MessageInput{Role: model.Developer, Text: "[Runtime context]\nroute changed"})
	result := model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "echo", Data: json.RawMessage("{\"text\":\"\"}")})}})
	_, err = m.Generate(ctx, model.NewRequest(model.RequestInput{Messages: []model.Message{user, out.Message, result, developer}}))
	if err != nil {
		t.Fatal(err)
	}
	var input []json.RawMessage
	select {
	case input = <-captured:
	case <-ctx.Done():
		t.Fatal("replay request not captured")
	}
	if len(input) != 5 {
		t.Fatalf("replayed steps: %d", len(input))
	}
	for i, expected := range []json.RawMessage{thought, call} {
		var actual bytes.Buffer
		if err := json.Compact(&actual, input[i+1]); err != nil {
			t.Fatal(err)
		}
		if actual.String() != string(expected) {
			t.Fatalf("native replay changed: %s", actual.String())
		}
	}
	var contextStep struct {
		Type    string
		Content []struct{ Text string }
	}
	if err := json.Unmarshal(input[4], &contextStep); err != nil || contextStep.Type != "user_input" || len(contextStep.Content) != 1 || contextStep.Content[0].Text != developer.Text() {
		t.Fatalf("portable runtime context changed: %s, %v", input[4], err)
	}
}

func TestOptionalUsageCountersAndAuthoritativeTotal(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		present     bool
		want        int64
	}{
		{"null", "null", false, 0},
		{"zero", "0", true, 0},
		{"positive", "7", true, 7},
		{"negative detail retained", "-3", true, -3},
		{"string", `"7"`, false, 0},
		{"exponent", "1e3", false, 0},
		{"decimal", "1.0", false, 0},
		{"boolean", "true", false, 0},
		{"overflow", "9223372036854775808", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"id":123,"model":false,"status":"completed","steps":[],"usage":{"total_input_tokens":0,"total_output_tokens":2,"total_tokens":0,"total_cached_tokens":%s,"total_thought_tokens":%s}}`, tc.value, tc.value)
			}))
			defer server.Close()
			m, err := bindGoogleModel(google.ClientConfig{Connection: providertest.Connection(t, "test"), BaseURL: server.URL}, google.ModelConfig{Model: "configured"})
			if err != nil {
				t.Fatal(err)
			}
			out, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{}))
			if err != nil {
				t.Fatal(err)
			}
			if out.InputTokenCount == nil || out.InputTokenCount.Tokens != 0 || out.InputTokenCount.Model != "configured" || out.Usage.TotalTokens != 0 || out.Metadata.ResponseID != "" || out.Metadata.Model != "" {
				t.Fatalf("usage or optional metadata changed: %+v", out)
			}
			for _, counter := range []*int64{out.Usage.CachedInputTokens, out.Usage.ReasoningTokens} {
				if (counter != nil) != tc.present || counter != nil && *counter != tc.want {
					t.Fatalf("counter: %v; expected presence=%t value=%d", counter, tc.present, tc.want)
				}
			}
		})
	}
}

func TestThoughtTokensIncludedOnlyInFallbackTotal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"status":"completed","steps":[],"usage":{"total_input_tokens":3,"total_output_tokens":2,"total_thought_tokens":7}}`)
	}))
	defer server.Close()
	m, err := bindGoogleModel(google.ClientConfig{Connection: providertest.Connection(t, "test"), BaseURL: server.URL}, google.ModelConfig{Model: "configured"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{}))
	if err != nil || out.Usage.TotalTokens != 12 {
		t.Fatalf("fallback usage: %+v %v", out.Usage, err)
	}
}

func bindGoogleModel(connection google.ClientConfig, config google.ModelConfig) (*google.Model, error) {
	client, err := google.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*google.Model), nil
}

func TestDefaultsAndGenerationExtensions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		options    google.Options
		generation string
	}{
		{"defaults", google.Options{}, `{"max_output_tokens":4096}`},
		{"typed option with extension", google.Options{ThinkingSummaries: "auto", ExtraBody: map[string]json.RawMessage{"generation_config": json.RawMessage(`{"future":true}`)}},
			`{"thinking_summaries":"auto","future":true,"max_output_tokens":4096}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent map[string]json.RawMessage
			client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
					return nil, err
				}
				return providertest.JSONResponse(r, http.StatusOK, `{"status":"completed","steps":[]}`), nil
			})}
			m, err := bindGoogleModel(google.ClientConfig{Connection: providertest.Connection(t, "test"), HTTPClient: client}, google.ModelConfig{Model: "configured", Options: tc.options})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Generate(t.Context(), model.NewRequest(model.RequestInput{})); err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(sent["generation_config"], &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.generation), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("generation_config = %s, want %s", sent["generation_config"], tc.generation)
			}
			delete(sent, "generation_config")
			if fields := slices.Sorted(maps.Keys(sent)); !slices.Equal(fields, []string{"input", "model", "store", "stream", "system_instruction"}) {
				t.Fatalf("options added request fields: %v", fields)
			}
		})
	}
}

func TestInvalidArgumentsPreserveNativeReplayAndUsage(t *testing.T) {
	for _, input := range []int{0, 9} {
		t.Run(fmt.Sprint(input), func(t *testing.T) {
			step := json.RawMessage(`{"type":"function_call","id":"call","name":"echo","arguments":["future"],"future_signature":"opaque"}`)
			var requests atomic.Int32
			replayed := make(chan json.RawMessage, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if requests.Add(1) == 1 {
					_, _ = fmt.Fprintf(w, `{"id":"reply","model":"reported","status":"completed","steps":[%s],"usage":{"total_input_tokens":%d,"total_output_tokens":3,"total_thought_tokens":2,"total_tokens":%d,"total_cached_tokens":0}}`, step, input, input+5)
					return
				}
				var body struct {
					Input []json.RawMessage `json:"input"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					http.Error(w, err.Error(), 400)
					return
				}
				if len(body.Input) == 2 {
					select {
					case replayed <- body.Input[1]:
					default:
					}
				} else {
					select {
					case replayed <- nil:
					default:
					}
				}
				_, _ = w.Write([]byte(`{"id":"next","model":"reported","status":"completed","steps":[],"usage":{"total_input_tokens":0,"total_output_tokens":0,"total_tokens":0}}`))
			}))
			defer server.Close()
			m, err := bindGoogleModel(google.ClientConfig{Connection: providertest.Connection(t, "test"), BaseURL: server.URL}, google.ModelConfig{Model: "test"})
			if err != nil {
				t.Fatal(err)
			}
			user := model.NewMessage(model.MessageInput{Role: model.User, Text: "hello"})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			out, err := m.Generate(ctx, model.NewRequest(model.RequestInput{Messages: []model.Message{user}}))
			if err == nil || !strings.Contains(err.Error(), "arguments") {
				t.Fatalf("invalid arguments accepted: %v", err)
			}
			if out.Message.Role() != model.Assistant || out.Message.Replay().Empty() {
				t.Fatalf("native failed reply lost: %+v", out)
			}
			if out.InputTokenCount == nil || !out.InputTokenCount.Known || out.InputTokenCount.Tokens != int64(input) {
				t.Fatalf("input count lost: %+v", out.InputTokenCount)
			}
			if out.Usage.InputTokens != int64(input) || out.Usage.OutputTokens != 3 || out.Usage.TotalTokens != int64(input+5) || out.Usage.ReasoningTokens == nil || *out.Usage.ReasoningTokens != 2 || out.Usage.CachedInputTokens == nil || *out.Usage.CachedInputTokens != 0 {
				t.Fatalf("reported usage lost: %+v", out.Usage)
			}
			if out.Metadata.ResponseID != "reply" || out.Metadata.Model != "reported" || out.Metadata.StopReason != "completed" {
				t.Fatalf("metadata lost: %+v", out.Metadata)
			}
			_, err = m.Generate(ctx, model.NewRequest(model.RequestInput{Messages: []model.Message{user, out.Message}}))
			if err != nil {
				t.Fatal(err)
			}
			var want, got bytes.Buffer
			if err := json.Compact(&want, step); err != nil {
				t.Fatal(err)
			}
			var captured json.RawMessage
			select {
			case captured = <-replayed:
			case <-ctx.Done():
				t.Fatal("replay request not captured")
			}
			if err := json.Compact(&got, captured); err != nil {
				t.Fatal(err)
			}
			if requests.Load() != 2 {
				t.Fatalf("unexpected retry: %d requests", requests.Load())
			}
			if !bytes.Equal(want.Bytes(), got.Bytes()) {
				t.Fatalf("native replay changed: %s", got.Bytes())
			}
		})
	}
}

// BenchmarkGoogleHTTP measures one generation against a deterministic native
// response. Fixed histories are seeded before timing and never grow in the loop.
func BenchmarkGoogleHTTP(b *testing.B) {
	for _, workload := range []struct {
		name                               string
		rounds, inputBytes, reasoningBytes int
	}{
		{"short", 0, 0, 0},
		{"history50", 50, 0, 0},
		{"reasoning128KiB", 0, 0, 128 << 10},
		{"reasoning1MiB", 0, 0, 1 << 20},
		{"context4MiB", 0, 4 << 20, 0},
	} {
		b.Run(workload.name, func(b *testing.B) {
			reply := fmt.Sprintf(`{"id":"reply","model":"fake","status":"completed","steps":[{"type":"thought","signature":"%s","summary":[]},{"type":"model_output","content":[{"type":"text","text":"done"}]}],"usage":{"total_input_tokens":3,"total_output_tokens":2,"total_thought_tokens":1,"total_tokens":6}}`, strings.Repeat("s", workload.reasoningBytes))
			seedRemaining := workload.rounds
			client := &http.Client{Transport: providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1beta/interactions" || r.Header.Get("X-Goog-Api-Key") != "test" {
					return nil, fmt.Errorf("unexpected request")
				}
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return nil, err
				}
				if err := r.Body.Close(); err != nil {
					return nil, err
				}
				responseBody := reply
				if seedRemaining > 0 {
					responseBody = fmt.Sprintf(`{"status":"requires_action","steps":[{"type":"thought","signature":"signed","summary":[]},{"type":"function_call","id":"call-%d","name":"echo","arguments":{}}]}`, seedRemaining)
					seedRemaining--
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(responseBody)), Request: r}, nil
			})}
			m, err := bindGoogleModel(google.ClientConfig{Connection: providertest.Connection(b, "test"), HTTPClient: client}, google.ModelConfig{Model: "fake"})
			if err != nil {
				b.Fatal(err)
			}
			req := model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "question" + strings.Repeat("x", workload.inputBytes)})},
				Tools: []model.ToolDefinition{providertest.ToolDefinition(model.ToolDefinitionInput{Name: "echo", Parameters: map[string]any{"type": "object"}})}}
			for i := 0; i < workload.rounds; i++ {
				seed, err := m.Generate(context.Background(), model.NewRequest(req))
				if err != nil || seed.Message.ToolCalls().Len() != 1 {
					b.Fatalf("seed: %+v %v", seed, err)
				}
				req.Messages = append(req.Messages, seed.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: seed.Message.ToolCalls().At(0).ID(), Name: "echo", Data: json.RawMessage("{\"text\":\"result\"}")})}}), model.NewMessage(model.MessageInput{Role: model.User, Text: "continue"}))
			}
			frozen := model.NewRequest(req)
			b.ReportAllocs()
			for b.Loop() {
				out, err := m.Generate(context.Background(), frozen)
				if err != nil || out.Message.Text() != "done" || out.Usage.TotalTokens != 6 {
					b.Fatalf("generation: %+v %v", out, err)
				}
			}
		})
	}
}
