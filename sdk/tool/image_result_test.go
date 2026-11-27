package tool_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"image"
	"image/png"
	"strings"
	"testing"
)

type invalidImageResult struct {
	im      model.Image
	failure error
}

func (invalidImageResult) Definition() tool.Definition {
	return tool.Definition{Name: "image_result", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}
}
func (f invalidImageResult) Execute(_ tool.Context, args json.RawMessage) (tool.Result, error) {
	if string(args) == `{"valid":true}` {
		return tool.Result{Data: json.RawMessage(`{}`), Content: []model.ContentPart{{Image: f.im}}}, nil
	}
	return tool.Result{Data: json.RawMessage(`{"partial":7}`), Content: []model.ContentPart{{Text: "before"}, {Text: "invalid", Image: f.im}, {Text: "invalid again", Image: f.im}, {Text: "after"}}}, f.failure
}
func TestMalformedToolImageContentIsRecoverable(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	im, err := model.NewImage("image/png", b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("partial execution error")
	r, err := tool.NewRegistry([]tool.Tool{invalidImageResult{im, sentinel}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := r.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "image_result", Arguments: json.RawMessage(`{}`)}))
	if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), "content part") || string(result.Data) != `{"partial":7}` {
		t.Fatalf("partial error lost: result=%v error=%v", result, err)
	}
	if len(result.Content) != 4 || result.Content[0].Text != "before" || result.Content[3].Text != "after" || !result.Content[1].Image.Empty() || !result.Content[2].Image.Empty() {
		t.Fatalf("content not safely preserved: %+v", result.Content)
	}
	if _, err = json.Marshal(model.NewToolResult(model.ToolResultInput{Data: result.Data, Content: result.Content})); err != nil {
		t.Fatalf("invalid content poisoned retained result: %v", err)
	}
	valid, err := r.Invoke(tool.Context{Context: t.Context()}, model.NewToolCall(model.ToolCallInput{Name: "image_result", Arguments: json.RawMessage(`{"valid":true}`)}))
	if err != nil || len(valid.Content) != 1 || valid.Content[0].Image.Empty() {
		t.Fatalf("next valid tool failed: %v", err)
	}
}
