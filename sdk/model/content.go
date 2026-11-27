package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ContentPart is an ordered text or image part. Image's zero value denotes text.
type ContentPart struct {
	Text  string `json:"text,omitempty"`
	Image Image  `json:"-"`
}

func (p ContentPart) MarshalJSON() ([]byte, error) {
	if p.Image.Empty() {
		return json.Marshal(struct {
			Text string `json:"text"`
		}{p.Text})
	}
	if p.Text != "" {
		return nil, fmt.Errorf("content part cannot contain both text and image")
	}
	return json.Marshal(struct {
		Image Image `json:"image"`
	}{p.Image})
}
func (p *ContentPart) UnmarshalJSON(b []byte) error {
	var v struct {
		Text  string `json:"text"`
		Image *Image `json:"image"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*p = ContentPart{Text: v.Text}
	if v.Image != nil {
		if v.Text != "" {
			return fmt.Errorf("content part cannot contain both text and image")
		}
		p.Image = *v.Image
	}
	return nil
}

// ContentText is a safe readable projection that never includes encoded image bytes.
func ContentText(parts []ContentPart) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteByte('\n')
		}
		if p.Image.Empty() {
			b.WriteString(p.Text)
		} else {
			fmt.Fprintf(&b, "[Image %s %dx%d omitted from text]", p.Image.MIMEType(), p.Image.Width(), p.Image.Height())
		}
	}
	return b.String()
}
