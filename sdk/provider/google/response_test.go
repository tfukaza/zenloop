package google_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/google"
)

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
			m, err := bindGoogleModel(google.ClientConfig{Connection: testConnection(t, "test"), BaseURL: server.URL}, google.ModelConfig{Model: "test"})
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
			if out.Metadata.ResponseID != "reply" || out.Metadata.Model != "reported" {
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
