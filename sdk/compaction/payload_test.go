package compaction_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/compaction"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/work"
)

func TestSummaryToolPayloadAppearsOnceWithMetadata(t *testing.T) {
	for i, raw := range []string{`{"value":"unique-payload-中文","padding":"` + strings.Repeat("x", 8000) + `"}`, `malformed-unique-payload-中文` + strings.Repeat("x", 8000)} {
		t.Run([]string{"valid", "malformed"}[i], func(t *testing.T) {
			var fragments strings.Builder
			var retained []model.Request
			var original []string
			summary := generator(func(_ context.Context, req model.Request) (model.Response, error) {
				text := req.Messages().At(0).Text()
				retained = append(retained, req)
				original = append(original, text)
				_, fragment, ok := strings.Cut(text, "(consecutive data; fragments may continue an exchange):\n")
				if !ok || !utf8.ValidString(fragment) {
					return model.Response{}, errors.New("invalid fragment")
				}
				fragments.WriteString(fragment)
				return answer("checkpoint"), nil
			})
			cfg := config(summary)
			cfg.SummaryInputWindowTokens = 500
			cfg.MaxSummaryCalls = 32
			c, err := compaction.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			s := session(t, &primary{count: func(req model.Request) (model.TokenCount, error) {
				for _, m := range req.Messages().All() {
					if m.ToolResults().Len() > 0 {
						return model.TokenCount{Known: true, Tokens: 2000}, nil
					}
				}
				return model.TokenCount{Known: true, Tokens: 500}, nil
			}}, c, nil)
			failure := &model.ToolError{Message: "tool failed"}
			info := &work.Info{ID: "work-one", Kind: "tool", Name: "echo", Status: "complete"}
			err = s.EditContext(t.Context(), func(ctx sdk.ContextEditContext) error {
				return ctx.Editor.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{
					{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "call-one", Name: "echo", Arguments: []byte(`not-json`)})}})},
					{Message: model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call-one", Name: "echo", Data: []byte(raw), Error: failure, Work: info})}})},
					{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "recent-one"})},
					{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "recent-two"})},
				}}))
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = run(t, s); err != nil {
				t.Fatal(err)
			}
			for i, req := range retained {
				if req.Messages().At(0).Text() != original[i] {
					t.Fatal("retained request changed after buffer reuse")
				}
			}
			text := fragments.String()
			if strings.Count(text, "unique-payload-") != 1 {
				t.Fatalf("payload occurrences: %d", strings.Count(text, "unique-payload-"))
			}
			dec := json.NewDecoder(strings.NewReader(text))
			var batch []struct {
				ToolCalls []struct {
					Arguments string `json:"arguments"`
				} `json:"tool_calls"`
				ToolResults []struct {
					CallID        string           `json:"call_id"`
					Name          string           `json:"name"`
					Data          string           `json:"data"`
					Error         *model.ToolError `json:"error"`
					Work          *work.Info       `json:"work"`
					ProviderError *model.ToolError `json:"provider_error"`
				} `json:"tool_results"`
			}
			if err := dec.Decode(&batch); err != nil {
				t.Fatal(err)
			}
			if len(batch) != 2 || batch[0].ToolCalls[0].Arguments != "not-json" {
				t.Fatal("tool batch or malformed arguments changed")
			}
			result := batch[1].ToolResults[0]
			if result.Data != raw || result.CallID != "call-one" || result.Name != "echo" || result.Error == nil || *result.Error != *failure || result.Work == nil || *result.Work != *info {
				t.Fatal("tool metadata changed")
			}
			if json.Valid([]byte(raw)) {
				if result.ProviderError != nil {
					t.Fatal("unexpected provider error")
				}
			} else if result.ProviderError == nil || result.ProviderError.Message != "invalid tool result" {
				t.Fatal("invalid-result provider failure lost")
			}
		})
	}
}

func TestFinalSummaryAtCallLimitReusesCountedRequest(t *testing.T) {
	var counted model.Message
	calls := 0
	summary := countedGenerator{count: func(req model.Request) int64 { counted = req.Messages().At(0); return 100 }, generator: func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if counted != req.Messages().At(0) {
			return model.Response{}, errors.New("accepted request was reconstructed")
		}
		return answer("checkpoint"), nil
	}}
	cfg := config(summary)
	cfg.MaxSummaryCalls = 1
	c, err := compaction.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := session(t, &primary{count: counter}, c, nil)
	seed(t, s, strings.Repeat("x", 8000), "recent")
	if _, err = run(t, s); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("summary calls=%d", calls)
	}
}
