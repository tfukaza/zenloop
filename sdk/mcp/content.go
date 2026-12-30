package mcp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// textualResult retains protocol data separately from the model-facing projection.
func textualResult(raw json.RawMessage) tool.Result {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	_ = decoder.Decode(&value)
	parts := []model.ContentPart{}
	var visit func(any)
	visit = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, entry := range x {
				visit(entry)
			}
		case map[string]any:
			if kind, ok := x["type"].(string); ok {
				switch kind {
				case "text":
					text, _ := x["text"].(string)
					parts = append(parts, model.ContentPart{Text: text})
					return
				case "image":
					mime, _ := x["mimeType"].(string)
					data, _ := x["data"].(string)
					parts = append(parts, mcpImagePart(mime, data))
					return
				case "audio":
					parts = append(parts, model.ContentPart{Text: fmt.Sprintf("[MCP %s content retained; native delivery is unavailable]", kind)})
					return
				case "resource":
				default:
					parts = append(parts, model.ContentPart{Text: "[MCP unsupported content retained; native delivery is unavailable]"})
					return
				case "resource_link":
					b, _ := json.Marshal(x)
					parts = append(parts, model.ContentPart{Text: string(b)})
					return
				}
			}
			if text, ok := x["text"].(string); ok {
				parts = append(parts, model.ContentPart{Text: text})
			}
			if blob, ok := x["blob"].(string); ok {
				mime, _ := x["mimeType"].(string)
				if strings.HasPrefix(mime, "image/") {
					parts = append(parts, mcpImagePart(mime, blob))
					return
				}
				parts = append(parts, model.ContentPart{Text: "[MCP binary resource retained; native delivery is unavailable]"})
			}
			for _, key := range []string{"content", "contents", "messages", "resource"} {
				if nested, ok := x[key]; ok {
					visit(nested)
				}
			}
		}
	}
	visit(value)
	if len(parts) == 0 {
		if object, ok := value.(map[string]any); ok {
			if structured, ok := object["structuredContent"]; ok {
				b, _ := json.Marshal(structured)
				parts = append(parts, model.ContentPart{Text: string(b)})
			} else if _, hasContent := object["content"]; !hasContent {
				parts = append(parts, model.ContentPart{Text: string(raw)})
			}
		}
	}
	return tool.Result{Data: raw, Content: parts}
}

func mcpImagePart(mime, encoded string) model.ContentPart {
	if base64.StdEncoding.DecodedLen(len(encoded)) > maxResponseBytes {
		return model.ContentPart{Text: "[MCP image exceeds image limit; retained in protocol data]"}
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err == nil {
		var image model.Image
		image, err = model.NewImage(mime, data)
		if err == nil {
			return model.ContentPart{Image: image}
		}
	}
	return model.ContentPart{Text: "[MCP invalid or unsupported image retained in protocol data]"}
}
