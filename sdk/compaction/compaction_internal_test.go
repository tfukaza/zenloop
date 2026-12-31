package compaction

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

func TestCompactionUsesOnlyOfferedDiscardIDs(t *testing.T) {
	offered := []runtimeCandidate{{ID: "one"}, {ID: "two"}}
	for _, tc := range []struct {
		name, response, checkpoint string
		discard                    []sdk.MessageID
	}{
		{"explicit", `{"checkpoint":"done","discard_runtime_context_ids":["two"]}`, "done", []sdk.MessageID{"two"}},
		{"absent", `{"checkpoint":"done"}`, "done", nil},
		{"incorrect type", `{"checkpoint":"done","discard_runtime_context_ids":"two"}`, "done", nil},
		{"unknown ID", `{"checkpoint":"done","discard_runtime_context_ids":["two","unknown"]}`, "done", nil},
		{"duplicate ID", `{"checkpoint":"done","discard_runtime_context_ids":["two","two"]}`, "done", nil},
		{"plain summary", "done", "done", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := parseSummaryDecision(tc.response, offered)
			var ids []sdk.MessageID
			for id := range result.discard {
				ids = append(ids, id)
			}
			if result.text != tc.checkpoint || !reflect.DeepEqual(ids, tc.discard) {
				t.Fatalf("unexpected summary decision: %+v", result)
			}
		})
	}
	long := strings.Repeat("🌲", 70)
	entries := []sdk.ContextMessage{
		{ID: "protected", Runtime: sdk.RuntimeContextRecord{Revision: 100}},
		{ID: "configured-result", Runtime: sdk.RuntimeContextRecord{Key: "result/submission"}},
		{ID: "running-tool", Runtime: sdk.RuntimeContextRecord{Key: "deferred_tools/build"}},
		{ID: "running-agent", Runtime: sdk.RuntimeContextRecord{Key: "agents/instance/agent-1"}},
		{ID: "running-definition", Runtime: sdk.RuntimeContextRecord{Key: "agents/definition/reviewer"}},
		{ID: "long", Message: model.NewMessage(model.MessageInput{Text: long})},
	}
	for range 40 {
		entries = append(entries, sdk.ContextMessage{ID: "more"})
	}
	entries[len(entries)-1].ID = "last"
	ctx := sdk.ContextManagementContext{Agent: &agentctx.Agent{BackgroundWork: []work.Info{
		{Kind: work.ToolKind, Name: "build", Status: work.Running},
		{Kind: work.AgentKind, Name: "reviewer", AgentID: "agent-1", Status: work.Running},
	}}}
	protected := ctx.ProtectedRuntimeKeys()
	active := func(record sdk.RuntimeContextRecord) bool { return record.Revision == 100 }
	result := runtimeCandidates(entries, 0, active, protected, toolExposures{})
	if len(result) != 32 || result[0].ID != "long" || !strings.HasSuffix(result[0].Context, "🌲…") || len(result[0].Context) >= len(long) {
		t.Fatalf("unexpected bounded candidates: %+v", result)
	}
	rotated := runtimeCandidates(entries, len(entries)-1, active, protected, toolExposures{})
	if len(rotated) != 32 || rotated[0].ID != "last" || rotated[1].ID != "long" {
		t.Fatalf("rotated candidates did not wrap: %+v", rotated)
	}
}

func TestRetentionSeparatesTaskControlFromConversation(t *testing.T) {
	entry := func(id, kind string, role model.Role, task string, call int) sdk.ContextMessage {
		meta := sdk.RuntimeContextRecord{Key: task, ModelCall: call}
		if kind == sdk.RuntimeContextKind {
			meta.Key, meta.Revision = id, 1
		}
		return sdk.ContextMessage{ID: sdk.MessageID(id), Kind: kind, Message: model.NewMessage(model.MessageInput{Role: role, Text: id}), Runtime: meta}
	}
	window := sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{
		entry("old-user", "", model.User, "", 0),
		entry("last-user", "", model.User, "", 0),
		entry("last-assistant", "", model.Assistant, "", 0),
		entry("catalog", sdk.RuntimeContextKind, model.Developer, "", 0),
		entry("historical-event", sdk.RuntimeEventKind, model.Developer, "past", 1),
		entry("pending-event", sdk.RuntimeEventKind, model.Developer, "current", 0),
		entry("old-continuation", sdk.RuntimeContinuationKind, model.Developer, "current", 1),
		entry("continuation", sdk.RuntimeContinuationKind, model.Developer, "current", 2),
	}})
	kept, protected, err := retention(window, 2, func(r sdk.RuntimeContextRecord) bool { return r.Key == "current" }, 2)
	if err != nil {
		t.Fatal(err)
	}
	var ids []sdk.MessageID
	for _, e := range kept {
		ids = append(ids, e.ID)
	}
	if !slices.Equal(ids, []sdk.MessageID{"last-user", "last-assistant", "historical-event", "pending-event", "continuation"}) ||
		!protected["last-user"] || !protected["last-assistant"] || !protected["continuation"] || !protected["pending-event"] || protected["historical-event"] {
		t.Fatalf("wrong preserved conversation or control: %v %v", ids, protected)
	}
}

type measuredModel struct{}

func (*measuredModel) ModelID() string { return "measured" }
func (*measuredModel) Generate(context.Context, model.Request) (model.Response, error) {
	panic("unexpected inference")
}
func (*measuredModel) CountInputTokens(context.Context, model.Request) (model.TokenCount, error) {
	return model.TokenCount{Known: true, Tokens: 500, Source: "reported_usage"}, nil
}

type uncomparableModel func()

func (uncomparableModel) ModelID() string { return "function" }
func (uncomparableModel) Generate(context.Context, model.Request) (model.Response, error) {
	panic("unexpected inference")
}

func TestHybridMeasurementRequiresUnchangedCompletePrefix(t *testing.T) {
	m := &measuredModel{}
	oldRequest := model.NewRequest(model.RequestInput{SystemPrompt: "fixed prompt", Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: strings.Repeat("a", 8000)})}})
	old, err := model.NewPreparedRequest(m, oldRequest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = old.TokenCount(t.Context()); err != nil {
		t.Fatal(err)
	}
	currentInput := oldRequest.Input()
	currentInput.Messages = append(currentInput.Messages, model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "reply"}), model.NewMessage(model.MessageInput{Role: model.User, Text: "next"}))
	current := model.NewRequest(currentInput)
	observation := &sdk.ModelObservation{Model: m, Request: old, OutputTokens: 80}
	makeContext := func(req model.Request, selected model.Model) sdk.ContextManagementContext {
		p, err := model.NewPreparedRequest(selected, req)
		if err != nil {
			t.Fatal(err)
		}
		return sdk.ContextManagementContext{Agent: &agentctx.Agent{Parameters: agentctx.AgentParameters{Model: selected}}, Request: p, Previous: observation}
	}
	count := hybrid(makeContext(current, m))
	if count.Source != model.TokenSourceReportedPlusEstimate || count.Accuracy != model.TokenAccuracyEstimate || count.Tokens < 580 || count.Tokens >= 700 {
		t.Fatalf("did not reuse measured prefix/output: %+v", count)
	}
	for _, change := range []string{"prompt", "message", "tools", "model", "transient", "opaque", "mcp", "namespaces", "active tools", "exposures", "replay boundary"} {
		t.Run(change, func(t *testing.T) {
			req := current.Input()
			var selected model.Model = m
			switch change {
			case "prompt":
				req.SystemPrompt = "changed"
			case "message":
				message := req.Messages[0].Input()
				message.Text += "edited"
				req.Messages[0] = model.NewMessage(message)
			case "tools":
				definition, err := model.NewToolDefinition(model.ToolDefinitionInput{Name: "new"})
				if err != nil {
					t.Fatal(err)
				}
				req.Tools = []model.ToolDefinition{definition}
			case "mcp":
				req.ProviderMCP = []model.ProviderMCP{{Name: "remote", URL: "https://example.com/mcp"}}
			case "namespaces":
				req.ToolNamespaces = []model.ToolNamespace{{Name: "group", Tools: []string{"lookup"}}}
			case "active tools":
				req.ActiveTools = []model.ToolDefinition{}
			case "exposures":
				req.ToolExposures = []model.ToolExposure{{BeforeMessage: 1, Baseline: true}}
			case "replay boundary":
				req.ToolReplayStart = 1
			case "model":
				selected = uncomparableModel(func() {})
			case "transient":
				withNotice := oldRequest.Input()
				withNotice.RequestOnlyMessages = []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "transient notice"})}
				previous, _ := model.NewPreparedRequest(m, model.NewRequest(withNotice))
				_, _ = previous.TokenCount(t.Context())
				copy := *observation
				copy.Request = previous
				ctx := makeContext(model.NewRequest(req), selected)
				ctx.Previous = &copy
				if got := hybrid(ctx); got.Source != model.TokenSourceLocalEstimate {
					t.Fatalf("transient reused: %+v", got)
				}
				return
			case "opaque":
				message := req.Messages[0].Input()
				message.Replay = model.NewReplay("provider", "model", "endpoint", []model.JSON{model.NewJSON([]byte(`{"value":"changed"}`))})
				req.Messages[0] = model.NewMessage(message)
			}
			if got := hybrid(makeContext(model.NewRequest(req), selected)); got.Source != model.TokenSourceLocalEstimate || got.Accuracy != model.TokenAccuracyEstimate || got.Tokens < 1000 {
				t.Fatalf("stale baseline: %+v", got)
			}
		})
	}
}

func windowMessages(window sdk.ContextWindow) []model.Message {
	messages := make([]model.Message, window.Len())
	for i, entry := range window.All() {
		messages[i] = entry.Message
	}
	return messages
}

func TestRetentionKeepsPairAndProtectsLatestUser(t *testing.T) {
	call := model.NewToolCall(model.ToolCallInput{ID: "call", Name: "echo", Arguments: []byte(`{}`)})
	window := sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{
		{ID: "old", Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "old"})},
		{ID: "latest-user", Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "latest"})},
		{ID: "optional", Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "optional"})},
		{ID: "call", Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{call}})},
		{ID: "result", Message: model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "echo", Data: []byte(`{}`)})}})},
	}})
	kept, protected, err := retention(window, 1, noActiveRun, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []sdk.MessageID{"latest-user", "call", "result"}
	if len(kept) != len(want) {
		t.Fatalf("retained %+v", kept)
	}
	for i, id := range want {
		if kept[i].ID != id || !protected[id] {
			t.Fatalf("lost protected exchange: %+v", kept)
		}
	}
	if got := reduceRetention(window.Input().Messages, protected); len(got) != 4 || got[0].ID != "latest-user" {
		t.Fatalf("wrong oldest-unit reduction: %+v", got)
	}
}

type nestedModel struct{ inner model.Model }

func (nestedModel) ModelID() string { return "nested" }
func (nestedModel) Generate(context.Context, model.Request) (model.Response, error) {
	panic("unexpected inference")
}
func TestModelIdentityAndLargeBudgetArithmetic(t *testing.T) {
	wrapped := nestedModel{inner: uncomparableModel(func() {})}
	if sameModel(wrapped, wrapped) {
		t.Fatal("unprovable identity compared equal")
	}
	if _, err := New(Config{InputWindowTokens: math.MaxInt64 / 4}); err != nil {
		t.Fatalf("valid large budget overflowed: %v", err)
	}
}

func TestEstimatePayloadByteLengths(t *testing.T) {
	request := func(prompt, text string, arguments, data []byte) model.Request {
		return model.NewRequest(model.RequestInput{SystemPrompt: prompt, Messages: []model.Message{
			model.NewMessage(model.MessageInput{Role: model.User, Text: text}),
			model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "c", Name: "echo", Arguments: arguments})}}),
			model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "c", Name: "echo", Data: data})}}),
		}})
	}
	base := estimateBytes(request("", "", nil, nil))
	for _, tc := range []struct {
		prompt, text    string
		arguments, data []byte
	}{
		{prompt: "plain"},
		{text: "quote\"\n\\中文"},
		{text: "\xff\n"},
		{data: []byte{}},
		{data: []byte(`{"text":"line\n"}`)},
		{data: []byte(` {"value":1} `)},
		{data: []byte("broken\xff")},
		{arguments: []byte(`{"path":"a.go"}`)},
		{arguments: []byte(strings.Repeat("invalid argument ", 1000))},
	} {
		want := int64(len(tc.prompt) + len(tc.text) + len(tc.arguments) + len(tc.data))
		if got := estimateBytes(request(tc.prompt, tc.text, tc.arguments, tc.data)) - base; got != want {
			t.Errorf("prompt=%q text=%q arguments=%d bytes data=%q: payload costs %d bytes, want %d", tc.prompt, tc.text, len(tc.arguments), tc.data, got, want)
		}
	}
}

var measuredLargeCount model.TokenCount

func BenchmarkLargePayloadCounting(b *testing.B) {
	for _, mib := range []int{4, 16} {
		text := strings.Repeat("line\n\"code\\中文", mib*(1<<20)/len("line\n\"code\\中文"))
		user := model.NewMessage(model.MessageInput{Role: model.User, Text: text})
		result := model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "call", Name: "echo", Data: tool.Text(text)})}})
		for _, kind := range []string{"full_text", "full_tool", "hybrid_new_tool", "hybrid_prompt"} {
			messages := []model.Message{user}
			if kind == "full_tool" {
				messages = []model.Message{result}
			}
			prompt := ""
			if kind == "hybrid_prompt" {
				prompt = text
			}
			req := model.NewRequest(model.RequestInput{SystemPrompt: prompt, Messages: messages})
			m := &measuredModel{}
			old, _ := model.NewPreparedRequest(m, req)
			if _, err := old.TokenCount(b.Context()); err != nil {
				b.Fatal(err)
			}
			if kind == "hybrid_new_tool" {
				messages = append(messages, result)
			} else {
				messages = append(messages, model.NewMessage(model.MessageInput{Role: model.User, Text: "next"}))
			}
			current, _ := model.NewPreparedRequest(m, model.NewRequest(model.RequestInput{SystemPrompt: prompt, Messages: messages}))
			ctx := sdk.ContextManagementContext{Agent: &agentctx.Agent{Parameters: agentctx.AgentParameters{Model: m}}, Request: current, Previous: &sdk.ModelObservation{Model: m, Request: old}}
			b.Run(fmt.Sprintf("%s/%dMiB", kind, mib), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if strings.HasPrefix(kind, "full_") {
						measuredLargeCount = estimate(req)
					} else {
						measuredLargeCount = hybrid(ctx)
					}
					if !measuredLargeCount.Known {
						b.Fatal("missing count")
					}
				}
			})
		}
	}
}

// BenchmarkNoopCompaction holds message count fixed while payload bytes grow.
// Construction and the initial reported token count are outside the timed loop.
func BenchmarkNoopCompaction(b *testing.B) {
	for _, mib := range []int{1, 4, 16} {
		b.Run(fmt.Sprintf("MiB=%d", mib), func(b *testing.B) {
			m := &measuredModel{}
			session, err := sdk.NewSession(b.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}}, sdk.SessionConfig{})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := session.Close(context.Background()); err != nil {
					b.Error(err)
				}
			})
			entries := make([]sdk.ContextMessage, 0, 48)
			for i := range 16 {
				id := fmt.Sprintf("call-%d", i)
				entries = append(entries,
					sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})},
					sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: id, Name: "echo", Arguments: []byte(`{}`)})}})},
					sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: id, Name: "echo", Data: tool.Text(strings.Repeat("x", mib*(1<<20)/16))})}})},
				)
			}
			err = session.EditContext(b.Context(), func(c sdk.ContextEditContext) error {
				return c.Editor.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{Messages: entries}))
			})
			if err != nil {
				b.Fatal(err)
			}
			window := session.ContextWindow()
			request, err := model.NewPreparedRequest(m, model.NewRequest(model.RequestInput{Messages: windowMessages(window)}))
			if err != nil {
				b.Fatal(err)
			}
			if _, err := request.TokenCount(b.Context()); err != nil {
				b.Fatal(err)
			}
			policy, err := New(Config{InputWindowTokens: 1 << 30})
			if err != nil {
				b.Fatal(err)
			}
			observation := &sdk.ModelObservation{Model: m, Request: request}
			b.ReportAllocs()
			for b.Loop() {
				err = session.EditContext(b.Context(), func(c sdk.ContextEditContext) error {
					return policy.Compact(sdk.ContextManagementContext{Context: c.Context, Agent: c.Agent, Request: request, Window: window, Editor: c.Editor, Previous: observation})
				})
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func benchmarkWindow(rounds int) sdk.ContextWindow {
	var w []sdk.ContextMessage
	for i := range rounds {
		id := fmt.Sprint(i)
		w = append(w,
			sdk.ContextMessage{ID: sdk.MessageID("u" + id), Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "question"})},
			sdk.ContextMessage{ID: sdk.MessageID("c" + id), Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: id, Name: "echo", Arguments: []byte(`{}`)})}})},
			sdk.ContextMessage{ID: sdk.MessageID("r" + id), Message: model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: id, Name: "echo", Data: []byte(`"` + strings.Repeat("x", 4096) + `"`)})}})},
		)
	}
	return sdk.NewContextWindow(sdk.ContextWindowInput{Messages: w})
}

func BenchmarkRetention(b *testing.B) {
	for _, n := range []int{100, 1000} {
		w := benchmarkWindow(n)
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := retention(w, 10, noActiveRun, 0); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkHybridMeasurement(b *testing.B) {
	for _, n := range []int{100, 1000} {
		m := &measuredModel{}
		w := benchmarkWindow(n)
		req := model.NewRequest(model.RequestInput{Messages: windowMessages(w)})
		old, err := model.NewPreparedRequest(m, req)
		if err != nil {
			b.Fatal(err)
		}
		if _, err = old.TokenCount(b.Context()); err != nil {
			b.Fatal(err)
		}
		input := req.Input()
		input.Messages = append(input.Messages, model.NewMessage(model.MessageInput{Role: model.User, Text: "next"}))
		req = model.NewRequest(input)
		current, err := model.NewPreparedRequest(m, req)
		if err != nil {
			b.Fatal(err)
		}
		ctx := sdk.ContextManagementContext{Agent: &agentctx.Agent{Parameters: agentctx.AgentParameters{Model: m}}, Request: current, Previous: &sdk.ModelObservation{Model: m, Request: old}}
		c := &Compactor{config: Config{InputWindowTokens: 100000000}}
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := c.measure(ctx, current, true); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestRetentionZeroProtectsNewestUserAndFinalBatch(t *testing.T) {
	w := benchmarkWindow(2)
	w = sdk.NewContextWindow(sdk.ContextWindowInput{Messages: append([]sdk.ContextMessage{{ID: "checkpoint", Kind: checkpointKind, Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "old checkpoint"})}}, w.Input().Messages...)})
	kept, protected, err := retention(w, 0, noActiveRun, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []sdk.MessageID{"u1", "c1", "r1"}
	if len(kept) != len(want) {
		t.Fatalf("kept %v", kept)
	}
	for i, id := range want {
		if kept[i].ID != id || !protected[id] {
			t.Fatalf("missing protected %s", id)
		}
	}
}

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
		req := a.summaryRequest("", "a", 1, 1, nil)
		a.compactor.config.SummaryInputWindowTokens = estimate(req).Tokens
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

type payloadSummary struct {
	native            bool
	calls, counts     int
	bytes, countBytes int64
	wire              *openai.Model
	wireCount         int64
	held              func()
}

func (*payloadSummary) ModelID() string { return "summary" }
func (m *payloadSummary) CountInputTokens(ctx context.Context, r model.Request) (model.TokenCount, error) {
	m.counts++
	if !m.native {
		return model.TokenCount{}, model.ErrTokenCountingUnsupported
	}
	count := (int64(r.PreparedSystemPrompt().Len()+r.Messages().At(0).PreparedText().Len()) + 1) / 2
	if m.wire != nil {
		m.wireCount = count
		return m.wire.CountInputTokens(ctx, r)
	}
	return model.TokenCount{Known: true, Tokens: count}, nil
}
func (m *payloadSummary) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	defer runtime.KeepAlive(r)
	if r.Messages().Len() != 1 || r.Messages().At(0).Role() != model.User || r.Tools().Len() != 0 {
		return model.Response{}, fmt.Errorf("unexpected summary request shape")
	}
	divisor := 4
	if m.native {
		divisor = 2
	}
	if (r.PreparedSystemPrompt().Len()+r.Messages().At(0).PreparedText().Len()+divisor-1)/divisor > 256<<10 {
		return model.Response{}, fmt.Errorf("summary input ceiling exceeded")
	}
	m.calls++
	if m.held != nil {
		m.held()
		m.held = nil
	}
	if m.wire != nil {
		return m.wire.Generate(ctx, r)
	}
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "checkpoint"}), StopReason: model.Complete}, nil
}

type payloadTransport func(*http.Request) (*http.Response, error)

func (f payloadTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func newPayloadProbe(native bool) (*payloadSummary, error) {
	m := &payloadSummary{native: native}
	transport := payloadTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if r.Method != http.MethodPost || r.URL.Host != "127.0.0.1" {
			return nil, fmt.Errorf("unexpected HTTP request")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if int64(len(body)) != r.ContentLength {
			return nil, fmt.Errorf("incorrect ContentLength")
		}
		var request struct {
			Instructions string
			Input        []struct{ Role, Content string }
		}
		if err = json.Unmarshal(body, &request); err != nil {
			return nil, err
		}
		if len(request.Input) != 1 || request.Input[0].Role != "user" || !strings.Contains(request.Instructions, "conversation checkpoint") {
			return nil, fmt.Errorf("incorrect summary wire request")
		}
		_, fragment, ok := strings.Cut(request.Input[0].Content, "(consecutive data; fragments may continue an exchange):\n")
		if !ok || fragment == "" || !utf8.ValidString(fragment) {
			return nil, fmt.Errorf("invalid summary wire fragment")
		}
		reply := `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"checkpoint"}]}]}`
		switch r.URL.Path {
		case "/v1/responses":
			m.bytes += int64(len(body))
		case "/v1/responses/input_tokens":
			m.countBytes += int64(len(body))
			reply = fmt.Sprintf(`{"input_tokens":%d}`, m.wireCount)
		default:
			return nil, fmt.Errorf("unexpected HTTP path")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(reply)), ContentLength: int64(len(reply)), Request: r}, nil
	})
	client, err := openai.NewClient(openai.ClientConfig{Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: "http://127.0.0.1/v1", Credential: credential.Config{Source: credential.None}}}, HTTPClient: &http.Client{Transport: transport}})
	if err != nil {
		return nil, err
	}
	wire, err := client.SelectModel(openai.ModelConfig{Model: "summary"})
	if err != nil {
		return nil, err
	}
	m.wire = wire.(*openai.Model)
	return m, nil
}

type payloadPrimary struct{}

func (*payloadPrimary) ModelID() string { return "primary" }
func (*payloadPrimary) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
}
func (*payloadPrimary) CountInputTokens(_ context.Context, r model.Request) (model.TokenCount, error) {
	tokens := int64(500)
	if r.Messages().Len() > 4 {
		tokens = 2_000_000
	}
	return model.TokenCount{Known: true, Tokens: tokens}, nil
}
func payloadWindow(mib, rounds int) sdk.ContextWindow {
	entries := make([]sdk.ContextMessage, 0, rounds*3+2)
	const unit = "source\n\t\"中文\\end"
	for i := range rounds {
		id := fmt.Sprint(i)
		text := strings.Repeat(unit, mib*(1<<20)/rounds/len(unit))
		entries = append(entries,
			sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "question " + id})},
			sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: id, Name: "echo", Arguments: []byte(`{}`)})}})},
			sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: id, Name: "echo", Data: tool.Text(text)})}})},
		)
	}
	entries = append(entries, sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: "latest question"})}, sdk.ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "latest answer"})})
	return sdk.NewContextWindow(sdk.ContextWindowInput{Messages: entries})
}
func runPayloadCompaction(ctx context.Context, w sdk.ContextWindow, summary *payloadSummary) error {
	primary := &payloadPrimary{}
	policy, err := New(Config{InputWindowTokens: 1_000_000, TargetTokens: 100_000, KeepRecentMessages: 2, SummaryTokens: 1024, MaxSummaryCalls: 256, Model: summary, SummaryInputWindowTokens: 256 << 10, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		return err
	}
	s, err := sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: primary}, Callbacks: sdk.AgentCallbacks{ManageContext: policy.Compact}}, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer s.Close(context.Background())
	if err = s.EditContext(ctx, func(c sdk.ContextEditContext) error { return c.Editor.Replace(w) }); err != nil {
		return err
	}
	err = s.Start("continue")
	if err != nil {
		return err
	}
	if _, err = s.Wait(ctx); err != nil {
		return err
	}
	if err = s.WaitIdle(ctx); err != nil {
		return err
	}
	result := s.ContextWindow()
	if result.Len() != 4 || result.At(0).Message.Text() != "[Conversation checkpoint]\ncheckpoint" {
		return fmt.Errorf("unexpected compacted window: %d", result.Len())
	}
	return nil
}

// BenchmarkPayloadCompaction includes session setup, context insertion, complete
// compaction and cleanup; immutable source fixture construction is untimed.
func BenchmarkPayloadCompaction(b *testing.B) {
	for _, mib := range []int{4, 16} {
		for _, rounds := range []int{1, 16} {
			for _, native := range []bool{false, true} {
				var probe *payloadSummary
				b.Run(fmt.Sprintf("MiB=%d/rounds=%d/native=%t", mib, rounds, native), func(b *testing.B) {
					w := payloadWindow(mib, rounds)
					if probe == nil {
						var err error
						probe, err = newPayloadProbe(native)
						if err != nil {
							b.Fatal(err)
						}
						if err := runPayloadCompaction(b.Context(), w, probe); err != nil {
							b.Fatal(err)
						}
					}
					summary := &payloadSummary{native: native}
					b.ReportAllocs()
					for b.Loop() {
						if err := runPayloadCompaction(b.Context(), w, summary); err != nil {
							b.Fatal(err)
						}
					}
					b.ReportMetric(float64(probe.bytes), "summary-wire-B/op")
					b.ReportMetric(float64(probe.countBytes), "count-wire-B/op")
					b.ReportMetric(float64(probe.calls), "summary-calls/op")
					b.ReportMetric(float64(probe.counts), "count-calls/op")
				})
			}
		}
	}
}

// BenchmarkPayloadCompactionHeldHeap reports post-GC live heap while the first
// summary request is held, with immutable source history retained in both
// checkpoints. Elapsed time includes the forced collections and is not a result.
func BenchmarkPayloadCompactionHeldHeap(b *testing.B) {
	for _, mib := range []int{4, 16} {
		b.Run(fmt.Sprintf("MiB=%d", mib), func(b *testing.B) {
			w := payloadWindow(mib, 16)
			var before, held runtime.MemStats
			for b.Loop() {
				runtime.GC()
				runtime.GC()
				runtime.ReadMemStats(&before)
				summary := &payloadSummary{held: func() { runtime.GC(); runtime.GC(); runtime.ReadMemStats(&held) }}
				if err := runPayloadCompaction(b.Context(), w, summary); err != nil {
					b.Fatal(err)
				}
			}
			runtime.KeepAlive(w)
			b.ReportMetric(float64(held.HeapAlloc), "held-heap-B")
			b.ReportMetric(float64(held.HeapAlloc)-float64(before.HeapAlloc), "incremental-heap-B")
		})
	}
}

func TestRuntimeBaselineDropsLoadedDeferredName(t *testing.T) {
	loaded := "deferred_tools/loaded"
	pending := "deferred_tools/pending"
	window := sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{
		{ID: "loadable", Kind: sdk.RuntimeBaselineKind, Runtime: sdk.RuntimeContextRecord{Key: loaded, Revision: 1}},
		{ID: "pending", Kind: sdk.RuntimeBaselineKind, Runtime: sdk.RuntimeContextRecord{Key: pending, Revision: 2}},
		{ID: "loaded", Kind: sdk.RuntimeContextKind, Runtime: sdk.RuntimeContextRecord{Key: loaded, Revision: 3, Removed: true}},
	}})
	baseline := runtimeBaseline(window)
	if len(baseline) != 1 || baseline[0].Runtime.Key != pending {
		t.Fatalf("unexpected deferred names in baseline: %v", baseline)
	}
}

func noActiveRun(sdk.RuntimeContextRecord) bool { return false }
