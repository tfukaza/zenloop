package openai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
)

func validateSingleUserRequest(body []byte, text string) error {
	var request struct {
		Model string
		Input []struct{ Role, Content string }
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return err
	}
	if request.Model != "configured" || len(request.Input) != 1 || request.Input[0].Role != "user" || request.Input[0].Content != text {
		return fmt.Errorf("unexpected model or input")
	}
	return nil
}

// BenchmarkOpenAIResponses measures incoming HTTP response decoding, native
// replay ownership, and diagnostics for one request; history does not grow.
func BenchmarkOpenAIResponses(b *testing.B) {
	for _, size := range []int{0, 128 << 10, 1 << 20} {
		b.Run(fmt.Sprintf("reasoning_bytes=%d", size), func(b *testing.B) {
			reply := fmt.Sprintf(`{"id":"response","model":"reported","status":"completed","output":[{"type":"reasoning","id":"reasoning","summary":[],"encrypted_content":%q},{"type":"message","id":"message","role":"assistant","phase":"final_answer","status":"completed","content":[{"type":"output_text","text":"done","annotations":[]}]}],"reasoning":{"context":"all_turns"},"prompt_cache_diagnostics":{"mode":"benchmark"},"input_transformations":[],"usage":{"input_tokens":17,"output_tokens":3,"total_tokens":20,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":2}}}`, strings.Repeat("a", size))
			calls := 0
			m := newResponseModel(b, &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
				body, err := readResponseRequest(r)
				if err != nil {
					return nil, err
				}
				if err := validateSingleUserRequest(body, "inspect"); err != nil {
					return nil, err
				}
				calls++
				return requestReply(r, 200, reply), nil
			})})
			req := responseRequest()
			ctx := context.Background()
			b.SetBytes(int64(len(reply)))
			b.ReportAllocs()
			for b.Loop() {
				out, err := m.Generate(ctx, req)
				if err != nil || out.StopReason != model.Complete || out.Message.Text() != "done" || out.InputTokenCount == nil || out.InputTokenCount.Tokens != 17 || out.Metadata.ResponseID != "response" {
					b.Fatalf("generate: %+v %v", out, err)
				}
			}
			if calls != b.N {
				b.Fatalf("unexpected request count: %d, want %d", calls, b.N)
			}
		})
	}
}

// BenchmarkOpenAIRequestEscaping records serialized request size as well as
// allocation cost so a faster encoding cannot hide wire expansion.
func BenchmarkOpenAIRequestEscaping(b *testing.B) {
	for _, tc := range []struct{ name, text string }{
		{"ascii", strings.Repeat("plain code and documentation. ", 1024)},
		{"html_code", strings.Repeat("<div data-x=\"a&b\">const x = a < b && b > c; 中文\\path\n</div>\n", 512)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var wireBytes int64
			calls := 0
			m := newResponseModel(b, &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
				body, err := readResponseRequest(r)
				if err != nil {
					return nil, err
				}
				if err := validateSingleUserRequest(body, tc.text); err != nil {
					return nil, err
				}
				wireBytes += int64(len(body))
				calls++
				return requestReply(r, 200, completeReply), nil
			})})
			req := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: tc.text})}})
			ctx := context.Background()
			b.ReportAllocs()
			for b.Loop() {
				out, err := m.Generate(ctx, req)
				if err != nil || out.StopReason != model.Complete {
					b.Fatalf("generate: %+v %v", out, err)
				}
			}
			if calls != b.N {
				b.Fatalf("unexpected request count: %d, want %d", calls, b.N)
			}
			b.ReportMetric(float64(wireBytes)/float64(b.N), "request-B/op")
		})
	}
}
