package providerutil

import (
	"encoding/base64"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/model"
)

// HasImages reports whether ordered content contains an image.
func HasImages(parts []model.ContentPart) bool {
	for _, p := range parts {
		if !p.Image.Empty() {
			return true
		}
	}
	return false
}

// ImageParts translates ordered content without exposing image bytes as text.
func ImageParts(parts []model.ContentPart, style string) []any {
	out := make([]any, 0, len(parts))
	for _, p := range parts {
		if p.Image.Empty() {
			kind := "text"
			if style == "openai" {
				kind = "input_text"
			}
			out = append(out, map[string]any{"type": kind, "text": p.Text})
			continue
		}
		im := p.Image
		data := base64.StdEncoding.EncodeToString(im.Bytes())
		switch style {
		case "openai":
			out = append(out, map[string]any{"type": "input_image", "image_url": "data:" + im.MIMEType() + ";base64," + data, "detail": "auto"})
		case "anthropic":
			out = append(out, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": im.MIMEType(), "data": data}})
		case "google":
			out = append(out, map[string]any{"type": "image", "mime_type": im.MIMEType(), "data": data})
		case "openrouter":
			out = append(out, map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:" + im.MIMEType() + ";base64," + data}})
		}
	}
	return out
}

// ValidateImages rejects unsupported content in direct provider requests.
func ValidateImages(m model.ImageInput, req model.Request) error {
	allowed := map[string]bool{}
	for _, mime := range m.ImageInputFormats() {
		allowed[mime] = true
	}
	check := func(parts []model.ContentPart) error {
		for _, p := range parts {
			if !p.Image.Empty() && p.Text != "" {
				return fmt.Errorf("content part cannot contain both text and image")
			}
			if !p.Image.Empty() && !allowed[p.Image.MIMEType()] {
				return fmt.Errorf("unsupported image format %q", p.Image.MIMEType())
			}
		}
		return nil
	}
	for _, msg := range req.Messages().All() {
		if msg.Role() != model.User && HasImages(msg.Content()) {
			return fmt.Errorf("image content is unsupported for role %q", msg.Role())
		}
		if err := check(msg.Content()); err != nil {
			return err
		}
		for _, r := range msg.ToolResults().All() {
			if err := check(r.Content()); err != nil {
				return err
			}
		}
	}
	return nil
}

// ToolImageParts preserves model-visible errors beside ordered result content.
func ToolImageParts(r model.ToolResult, style string) []any {
	parts := r.Content()
	if r.HasError() {
		parts = append(parts, model.ContentPart{Text: "Tool error: " + r.Error().Message})
	}
	return ImageParts(parts, style)
}
