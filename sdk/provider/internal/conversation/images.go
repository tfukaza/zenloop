package conversation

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

// PartEncoder maps ordered content to one wire format's native parts. TextType
// is the native type of a text part; Image builds an image part from a media
// type and standard base64 data.
type PartEncoder struct {
	TextType string
	Image    func(mimeType, data string) map[string]any
}

// Parts translates ordered content without exposing image bytes as text.
func (e PartEncoder) Parts(parts []model.ContentPart) []any {
	out := make([]any, 0, len(parts))
	for _, p := range parts {
		if p.Image.Empty() {
			out = append(out, map[string]any{"type": e.TextType, "text": p.Text})
			continue
		}
		out = append(out, e.Image(p.Image.MIMEType(), base64.StdEncoding.EncodeToString(p.Image.Bytes())))
	}
	return out
}

// ToolResultParts preserves model-visible errors beside ordered result content.
func (e PartEncoder) ToolResultParts(r model.ToolResult) []any {
	parts := r.Content()
	if r.HasError() {
		parts = append(parts, model.ContentPart{Text: "Tool error: " + r.Error().Message})
	}
	return e.Parts(parts)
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
