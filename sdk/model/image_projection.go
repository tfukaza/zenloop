package model

import "slices"

// PrepareImageInput projects images for one destination without modifying retained history.
func PrepareImageInput(m Model, req Request, enabled bool) (Request, error) {
	formats := []string{"image/png", "image/jpeg", "image/webp", "image/gif"}
	if capable, ok := m.(ImageInput); ok {
		formats = capable.ImageInputFormats()
	}
	needs := func(parts []ContentPart) bool {
		for _, p := range parts {
			if !p.Image.Empty() && (!enabled || !slices.Contains(formats, p.Image.MIMEType())) {
				return true
			}
		}
		return false
	}
	changed := false
	for _, msg := range req.Messages().All() {
		if needs(msg.contentParts()) {
			changed = true
			break
		}
		for _, r := range msg.ToolResults().All() {
			if needs(r.contentParts()) {
				changed = true
				break
			}
		}
		if changed {
			break
		}
	}
	if !changed {
		return req, nil
	}
	project := func(parts []ContentPart) []ContentPart {
		if parts == nil {
			return nil
		}
		out := slices.Clone(parts)
		for i, p := range out {
			if !p.Image.Empty() && (!enabled || !slices.Contains(formats, p.Image.MIMEType())) {
				out[i] = ContentPart{Text: ContentText([]ContentPart{p})}
			}
		}
		return out
	}
	in := req.Input()
	visit := func(messages []Message) {
		for i, msg := range messages {
			affected := needs(msg.contentParts())
			for _, r := range msg.ToolResults().All() {
				affected = affected || needs(r.contentParts())
			}
			if !affected {
				continue
			}
			v := msg.Input()
			v.Content = project(v.Content)
			changed := !slices.Equal(v.Content, msg.contentParts())
			for j, r := range v.ToolResults {
				if !needs(r.contentParts()) {
					continue
				}
				ri := r.Input()
				ri.Content = project(ri.Content)
				if !slices.Equal(ri.Content, r.contentParts()) {
					v.ToolResults[j] = NewToolResult(ri)
					changed = true
				}
			}
			if changed {
				messages[i] = NewMessage(v)
			}
		}
	}
	visit(in.Messages)
	visit(in.RequestOnlyMessages)
	return NewRequest(in), nil
}
