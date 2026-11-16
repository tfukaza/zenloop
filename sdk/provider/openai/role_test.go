package openai_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
)

func TestOpenAIRejectsNonAssistantOutputMessages(t *testing.T) {
	for _, tc := range []struct {
		name, role string
		valid      bool
	}{
		{"assistant", `"role":"assistant",`, true},
		{"missing", "", false},
		{"null", `"role":null,`, false},
		{"user", `"role":"user",`, false},
		{"system", `"role":"system",`, false},
		{"developer", `"role":"developer",`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			m := newResponseModel(t, &http.Client{Transport: requestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if _, err := readResponseRequest(r); err != nil {
					return nil, err
				}
				body := fmt.Sprintf(`{"id":"role-response","status":"completed","output":[{"type":"message",%s"content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":13,"output_tokens":2,"total_tokens":15}}`, tc.role)
				return requestReply(r, http.StatusOK, body), nil
			})})
			out, err := m.Generate(t.Context(), responseRequest())
			if (err == nil) != tc.valid {
				t.Fatalf("unexpected role outcome: %v", err)
			}
			if calls != 1 || out.Message.Replay().Empty() || out.Metadata.ResponseID != "role-response" || out.Usage.InputTokens != 13 || out.Usage.OutputTokens != 2 || out.Usage.TotalTokens != 15 || out.InputTokenCount == nil || out.InputTokenCount.Tokens != 13 {
				t.Fatalf("response diagnostics lost or request retried: %+v calls=%d", out, calls)
			}
			if tc.valid && (out.StopReason != model.Complete || out.Message.Text() != "answer") {
				t.Fatalf("valid assistant output rejected: %+v", out)
			}
		})
	}
}
