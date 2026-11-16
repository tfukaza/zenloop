package google_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/google"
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
	m, err := bindGoogleModel(google.ClientConfig{Connection: testConnection(t, "test"), BaseURL: server.URL + "/prefix/"}, google.ModelConfig{Model: "configured", MaxOutputTokens: 123, Options: google.Options{}, ThinkingLevel: "low"})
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
	_, err = m.Generate(ctx, model.NewRequest(model.RequestInput{Messages: []model.Message{user, out.Message, model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "echo", Data: json.RawMessage("{\"text\":\"\"}")})}})}}))
	if err != nil {
		t.Fatal(err)
	}
	var input []json.RawMessage
	select {
	case input = <-captured:
	case <-ctx.Done():
		t.Fatal("replay request not captured")
	}
	if len(input) != 4 {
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
			m, err := bindGoogleModel(google.ClientConfig{Connection: testConnection(t, "test"), BaseURL: server.URL}, google.ModelConfig{Model: "configured"})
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
	m, err := bindGoogleModel(google.ClientConfig{Connection: testConnection(t, "test"), BaseURL: server.URL}, google.ModelConfig{Model: "configured"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := m.Generate(context.Background(), model.NewRequest(model.RequestInput{}))
	if err != nil || out.Usage.TotalTokens != 12 {
		t.Fatalf("fallback usage: %+v %v", out.Usage, err)
	}
}
