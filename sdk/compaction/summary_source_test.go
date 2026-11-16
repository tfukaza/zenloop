package compaction

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestSummarySourceUTF8Boundaries(t *testing.T) {
	const original = "a日本語🌲\nlast"
	for limit := 4; limit <= len(original)+1; limit++ {
		source := summarySource{reader: strings.NewReader(original)}
		var got strings.Builder
		for i := 0; ; i++ {
			if i > len(original) {
				t.Fatal("source made no progress")
			}
			end, err := source.peek(limit)
			if err != nil {
				t.Fatal(err)
			}
			if len(source.pending) == 0 {
				break
			}
			fragment := source.pending[:end]
			if len(fragment) == 0 || !utf8.Valid(fragment) {
				t.Fatalf("limit %d split UTF8: %q", limit, fragment)
			}
			got.Write(fragment)
			source.consume(end)
		}
		if got.String() != original {
			t.Fatalf("limit %d lost or repeated text", limit)
		}
	}
}

func TestTranscriptEmptyDataProviderError(t *testing.T) {
	for _, tc := range []struct {
		name    string
		data    []byte
		invalid bool
	}{{"nil", nil, false}, {"empty", []byte{}, true}, {"null", []byte("null"), false}} {
		t.Run(tc.name, func(t *testing.T) {
			messages := model.NewList([]sdk.ContextMessage{{Message: model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "one", Data: tc.data})}})}})
			raw, err := json.Marshal(transcriptMessages(messages))
			if err != nil {
				t.Fatal(err)
			}
			var got []struct {
				ToolResults []struct {
					Data          string           `json:"data"`
					ProviderError *model.ToolError `json:"provider_error"`
				} `json:"tool_results"`
			}
			if err = json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			result := got[0].ToolResults[0]
			if result.Data != string(tc.data) || (result.ProviderError != nil) != tc.invalid {
				t.Fatalf("wrong projection: %s", raw)
			}
		})
	}
}

func TestFragmentLimitUsesRoundingSlack(t *testing.T) {
	a := attempt{compactor: &Compactor{config: Config{}}}
	for pad := range 4 {
		a.reference = strings.Repeat("x", pad)
		req := a.summaryRequest("", "a", 1, 1)
		// One user message contributes role+framing (36), tools null (4), request (128).
		fullBytes := int64(req.PreparedSystemPrompt().Len()+req.Messages().At(0).PreparedText().Len()) + 168
		a.compactor.config.SummaryInputWindowTokens = (fullBytes + 3) / 4
		if limit := a.fragmentLimit("", 1, 1); limit < 1 {
			t.Fatalf("padding %d: one-byte fragment fits ceiling but allowance=%d", pad, limit)
		}
	}
}

func TestSummarySourcePrefersCompleteUnits(t *testing.T) {
	const first = `[{"text":"first"}]` + "\n"
	const second = `[{"text":"second"}]`
	const oversized = `[{"text":"one oversized exchange"}]`
	for _, tc := range []struct {
		name, text string
		limit      int
		want       string
	}{
		{"prefer boundary", first + second, len(first) + 5, first},
		{"fitting EOF", first + second, len(first) + len(second), first + second},
		{"oversized unit", oversized, 10, oversized[:10]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := summarySource{reader: strings.NewReader(tc.text)}
			end, err := source.peek(tc.limit)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(source.pending[:end]); got != tc.want {
				t.Fatalf("fragment=%q, want %q", got, tc.want)
			}
			source.consume(end)
			var rest strings.Builder
			for len(source.pending) > 0 || !source.eof {
				end, err = source.peek(tc.limit)
				if err != nil {
					t.Fatal(err)
				}
				if end == 0 && len(source.pending) > 0 {
					t.Fatal("source made no progress")
				}
				rest.Write(source.pending[:end])
				source.consume(end)
			}
			if tc.want+rest.String() != tc.text {
				t.Fatal("fragment boundary lost or repeated content")
			}
		})
	}
}
