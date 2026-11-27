package mcp

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"testing"
)

func TestMCPValidImageBlocksAndBlobs(t *testing.T) {
	var b bytes.Buffer
	png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 3, 2)))
	for _, blob := range []bool{false, true} {
		var value any
		if blob {
			value = map[string]any{"contents": []any{map[string]any{"uri": "test://image", "mimeType": "image/png", "blob": b.Bytes()}}}
		} else {
			value = map[string]any{"content": []any{map[string]any{"type": "text", "text": "before"}, map[string]any{"type": "image", "mimeType": "image/png", "data": b.Bytes()}, map[string]any{"type": "text", "text": "after"}}}
		}
		raw, _ := json.Marshal(value)
		result := textualResult(raw)
		index := 1
		if blob {
			index = 0
		}
		if len(result.Content) <= index || result.Content[index].Image.Width() != 3 {
			t.Fatalf("image missing: %+v", result.Content)
		}
		if !bytes.Equal(result.Data, raw) {
			t.Fatal("protocol data changed")
		}
	}
}
