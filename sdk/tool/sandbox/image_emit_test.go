package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"
)

type imageEmitFixture struct {
	im      model.Image
	padding int
}

func (imageEmitFixture) Definition() tool.Definition {
	return tool.Definition{Name: "picture", Parameters: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}}
}
func (f imageEmitFixture) Execute(tool.Context, json.RawMessage) (tool.Result, error) {
	return tool.Result{Data: json.RawMessage(`{}`), Content: []model.ContentPart{{Image: f.im}, {Text: strings.Repeat("x", f.padding)}}}, nil
}
func TestPythonExplicitImageEmission(t *testing.T) {
	pythonAvailable(t)
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	im, err := model.NewImage("image/png", b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name           string
		emit           bool
		limit, padding int
	}{{"intermediate hidden", false, 0, 0}, {"explicit emitted", true, 0, 0}, {"above old frame", true, 11 << 20, 9 << 20}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			e, err := New(Config{Backend: runnerBackend{t}, Tools: []tool.Tool{imageEmitFixture{im, tc.padding}}, MaxPayloadBytes: tc.limit})
			if err != nil {
				t.Fatal(err)
			}
			files, err := workspace.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer files.Close()
			source := "from zenloop_tools import tools, ToolError\nimport sys\nr = tools.call_result('picture', {})\nprint('stdout retained')\nprint('stderr retained', file=sys.stderr)\n"
			if tc.emit {
				source += "bad = dict(r['content'][0]); bad['text'] = 'invalid union'\ntry:\n tools.emit_image(bad)\nexcept ToolError:\n print('recovered malformed image')\nelse:\n raise RuntimeError('invalid emission accepted')\ntools.emit_image(r['content'][0])\n"
			}
			args, _ := json.Marshal(map[string]string{"code": source})
			result, err := e.CodeTool().Execute(tool.Context{Context: ctx, Files: files}, args)
			if err != nil {
				t.Fatal(err)
			}
			var output struct{ Stdout, Stderr string }
			if err = json.Unmarshal(result.Data, &output); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.Stdout, "stdout retained") || !strings.Contains(output.Stderr, "stderr retained") {
				t.Fatalf("output lost: %s", result.Data)
			}
			images := 0
			for _, p := range result.Content {
				if !p.Image.Empty() {
					images++
					if !bytes.Equal(p.Image.Bytes(), im.Bytes()) {
						t.Fatal("image changed")
					}
				}
			}
			if images != map[bool]int{false: 0, true: 1}[tc.emit] {
				t.Fatalf("unexpected image count %d", images)
			}
			text := model.NewToolResult(model.ToolResultInput{Data: result.Data, Content: result.Content}).Envelope()
			if !strings.Contains(text, "stdout retained") || !strings.Contains(text, "stderr retained") || strings.Contains(text, "iVBOR") {
				t.Fatalf("incorrect text projection: %s", text)
			}
		})
	}
}

func TestSandboxRejectsInvalidPayloadLimits(t *testing.T) {
	for _, n := range []int{-1, int(^uint(0) >> 1)} {
		if _, err := New(Config{Backend: runnerBackend{t}, MaxPayloadBytes: n}); err == nil {
			t.Fatalf("accepted invalid limit %d", n)
		}
	}
}
