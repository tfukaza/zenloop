package model

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type imageProjectionModel struct{ formats []string }

func (imageProjectionModel) ModelID() string { return "projection" }
func (imageProjectionModel) Generate(context.Context, Request) (Response, error) {
	return Response{}, nil
}
func (m imageProjectionModel) ImageInputFormats() []string { return m.formats }
func TestImageProjectionLeavesRetainedContent(t *testing.T) {
	im, err := NewImage("image/png", imageFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	parts := []ContentPart{{Text: "before"}, {Image: im}, {Text: "after"}}
	result := NewToolResult(ToolResultInput{CallID: "call", Data: json.RawMessage(`{"binary":"private"}`), Content: parts, Error: &ToolError{Message: "partial"}})
	req := NewRequest(RequestInput{Messages: []Message{NewMessage(MessageInput{Role: User, Content: parts}), NewMessage(MessageInput{Role: Tool, ToolResults: []ToolResult{result}})}, RequestOnlyMessages: []Message{NewMessage(MessageInput{Role: User, Content: parts})}})
	m := imageProjectionModel{[]string{"image/png"}}
	for _, enabled := range []bool{false, true, false, true} {
		out, err := PrepareImageInput(m, req, enabled)
		if err != nil {
			t.Fatal(err)
		}
		if out.RequestOnlyMessages().Len() != 1 {
			t.Fatal("lost suffix")
		}
		if out.Messages().At(0).Content()[1].Image.Empty() == enabled {
			t.Fatal("wrong user projection")
		}
		r := out.Messages().At(1).ToolResults().At(0)
		if r.Content()[1].Image.Empty() == enabled || !strings.Contains(r.Envelope(), "partial") || strings.Contains(r.Envelope(), "private") {
			t.Fatal("wrong tool projection")
		}
		if req.Messages().At(0).Content()[1].Image.Empty() {
			t.Fatal("mutated history")
		}
	}
	out, _ := PrepareImageInput(imageProjectionModel{}, req, true)
	if !out.Messages().At(0).Content()[1].Image.Empty() {
		t.Fatal("unsupported adapter exposed image")
	}
}
