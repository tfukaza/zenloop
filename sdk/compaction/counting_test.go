package compaction

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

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
	old, err := sdk.NewPreparedRequest(m, oldRequest)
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
		p, err := sdk.NewPreparedRequest(selected, req)
		if err != nil {
			t.Fatal(err)
		}
		return sdk.ContextManagementContext{Agent: &agentctx.Agent{Parameters: agentctx.AgentParameters{Model: selected}}, Request: p, Previous: observation}
	}
	count := hybrid(makeContext(current, m))
	if count.Source != "reported_plus_estimate" || count.Tokens < 580 || count.Tokens >= 700 {
		t.Fatalf("did not reuse measured prefix/output: %+v", count)
	}
	for _, change := range []string{"prompt", "message", "tools", "model", "transient", "opaque"} {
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
			case "model":
				selected = uncomparableModel(func() {})
			case "transient":
				withNotice := oldRequest.Input()
				withNotice.RequestOnlyMessages = []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "transient notice"})}
				previous, _ := sdk.NewPreparedRequest(m, model.NewRequest(withNotice))
				_, _ = previous.TokenCount(t.Context())
				copy := *observation
				copy.Request = previous
				ctx := makeContext(model.NewRequest(req), selected)
				ctx.Previous = &copy
				if got := hybrid(ctx); got.Source != "local_estimate" {
					t.Fatalf("transient reused: %+v", got)
				}
				return
			case "opaque":
				message := req.Messages[0].Input()
				message.Replay = model.NewReplay("provider", "model", "endpoint", []model.JSON{model.NewJSON([]byte(`{"value":"changed"}`))})
				req.Messages[0] = model.NewMessage(message)
			}
			if got := hybrid(makeContext(model.NewRequest(req), selected)); got.Source != "local_estimate" || got.Tokens < 1000 {
				t.Fatalf("stale baseline: %+v", got)
			}
		})
	}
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
	kept, protected, err := retention(window, 1)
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

func TestMalformedArgumentsRemainInertTranscriptData(t *testing.T) {
	args := strings.Repeat("invalid argument ", 1000)
	window := sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{
		{ID: "call", Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "c", Name: "bad", Arguments: []byte(args)})}})},
		{ID: "result", Message: model.NewMessage(model.MessageInput{Role: model.Tool, ToolResults: []model.ToolResult{model.NewToolResult(model.ToolResultInput{CallID: "c", Name: "bad", Error: &model.ToolError{Message: "invalid arguments"}})}})},
	}})
	records, err := transcript(window)
	if err != nil {
		t.Fatal(err)
	}
	var messages []struct {
		ToolCalls []struct {
			Arguments string `json:"arguments"`
		} `json:"tool_calls"`
	}
	if err := json.NewDecoder(records).Decode(&messages); err != nil {
		t.Fatal(err)
	}
	if messages[0].ToolCalls[0].Arguments != args {
		t.Fatal("lost malformed argument data")
	}
	if count := estimate(model.NewRequest(model.RequestInput{Messages: windowMessages(window)})); count.Tokens < 4000 {
		t.Fatalf("silently undercounted malformed argument: %+v", count)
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
