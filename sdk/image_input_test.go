package sdk_test

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

type imageModel struct {
	t       *testing.T
	enabled bool
	calls   int
}

func (m *imageModel) ModelID() string { return "image-fake" }
func (m *imageModel) Generate(_ context.Context, r model.Request) (model.Response, error) {
	m.calls++
	parts := r.Messages().At(0).Content()
	if len(parts) != 3 {
		m.t.Fatalf("parts %v", parts)
	}
	if parts[1].Image.Empty() == m.enabled {
		m.t.Fatalf("image exposure enabled=%v parts=%v", m.enabled, parts)
	}
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
}
func TestImageInputDefaultOffAndRetained(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled", true: "enabled"}[enabled], func(t *testing.T) {
			var b bytes.Buffer
			_ = png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 2, 2)))
			im, err := model.NewImage("image/png", b.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			m := &imageModel{t: t, enabled: enabled}
			s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m, Images: enabled}}, sdk.SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close(context.Background())
			input := sdk.UserMessage{Content: []model.ContentPart{{Text: "before"}, {Image: im}, {Text: "after"}}}
			if err = s.StartInput(input); err != nil {
				t.Fatal(err)
			}
			if _, err = s.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			if s.ContextWindow().At(0).Message.Content()[1].Image.Empty() {
				t.Fatal("history lost image")
			}
			if _, err = s.Submit(t.Context(), sdk.Operation{Input: &sdk.UserMessage{Text: "text", Content: input.Content}}); err == nil {
				t.Fatal("accepted both text and multipart content")
			}
		})
	}
}

func TestImageInputToggleRetainsHistory(t *testing.T) {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 2, 2)))
	im, err := model.NewImage("image/png", b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	m := &imageModel{t: t}
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	for i, enabled := range []bool{false, true, false, true} {
		if i > 0 {
			h, e := s.Update(t.Context(), sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Images: &enabled}})
			if e != nil {
				t.Fatal(e)
			}
			if _, e = h.Wait(t.Context()); e != nil {
				t.Fatal(e)
			}
		}
		m.enabled = enabled
		if i == 0 {
			err = s.StartInput(sdk.UserMessage{Content: []model.ContentPart{{Text: "before"}, {Image: im}, {Text: "after"}}})
		} else {
			err = s.Start("again")
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(s.ContextWindow().At(0).Message.Content()[1].Image.Bytes(), im.Bytes()) {
		t.Fatal("toggle changed retained bytes")
	}
}

func TestCallbackImagesAreGated(t *testing.T) {
	for _, manage := range []bool{false, true} {
		t.Run(map[bool]string{false: "prepare", true: "manage"}[manage], func(t *testing.T) {
			var b bytes.Buffer
			_ = png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 2, 2)))
			im, err := model.NewImage("image/png", b.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			replace := func(e *sdk.ContextEditor) error {
				return e.Replace(sdk.NewContextWindow(sdk.ContextWindowInput{Messages: []sdk.ContextMessage{{Message: model.NewMessage(model.MessageInput{Role: model.User, Content: []model.ContentPart{{Text: "before"}, {Image: im}, {Text: "after"}}})}}}))
			}
			m := &imageModel{t: t}
			def := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}}
			if manage {
				def.Callbacks.ManageContext = func(c sdk.ContextManagementContext) error { return replace(c.Editor) }
			} else {
				def.Callbacks.PrepareContext = func(c sdk.ModelCallContext) (sdk.ContextPreparation, error) {
					return sdk.ContextPreparation{}, replace(c.Editor)
				}
			}
			s, err := sdk.NewSession(t.Context(), def, sdk.SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close(context.Background())
			if err = s.Start("task"); err != nil {
				t.Fatal(err)
			}
			if _, err = s.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestImageInputQueueByteBoundary(t *testing.T) {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 2, 2)))
	im, err := model.NewImage("image/png", b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range []int{-1, 0} {
		m := &imageModel{t: t}
		s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m}}, sdk.SessionConfig{QueueLimits: sdk.QueueLimits{MaxBytes: im.Len() + len("beforeafter") + extra}})
		if err != nil {
			t.Fatal(err)
		}
		input := sdk.UserMessage{Content: []model.ContentPart{{Text: "before"}, {Image: im}, {Text: "after"}}}
		err = s.StartInput(input)
		if extra < 0 {
			if err == nil || s.History().Len() != 0 {
				t.Fatal("oversize image changed history")
			}
		} else {
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if err = s.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

type noImageModel struct{ imageModel }

func (*noImageModel) ImageInputFormats() []string { return nil }
func TestImageModelUpdateIsAtomic(t *testing.T) {
	m := &imageModel{t: t, enabled: true}
	s, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: m, Images: true}}, sdk.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	var incompatible model.Model = &noImageModel{}
	h, err := s.Update(t.Context(), sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &incompatible}})
	if err == nil {
		_, err = h.Wait(t.Context())
	}
	if err == nil {
		t.Fatal("accepted incompatible model")
	}
	if s.Parameters().Model != m || !s.Parameters().Images {
		t.Fatal("rejected update mutated parameters")
	}
	if _, err = sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: incompatible, Images: true}}, sdk.SessionConfig{}); err == nil {
		t.Fatal("accepted incompatible startup")
	}
}

func resultText(result model.ToolResult) string {
	if result.HasError() {
		return result.Error().Message
	}
	var output struct {
		Text         string `json:"text"`
		Instructions string `json:"instructions"`
	}
	if result.Data().Decode(&output) == nil {
		if output.Instructions != "" {
			return output.Instructions
		}
		if output.Text != "" {
			return output.Text
		}
	}
	return result.Data().String()
}

func historyText(messages model.List[model.Message]) string {
	var text strings.Builder
	for _, message := range messages.All() {
		text.WriteString(message.Text())
		text.WriteByte('\n')
	}
	return text.String()
}
