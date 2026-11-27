package tracing

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"
)

// ContentConfig explicitly enables payload categories. Filter runs before truncation.
// Record limits count content values across operation and result attributes, excluding metadata.
type ContentConfig struct {
	ModelInput, ModelOutput, ToolArguments, ToolResults, Errors bool
	MaxBytesPerField, MaxBytesPerRecord                         int
	Filter                                                      func(context.Context, Content) (string, bool)
}

// Content is application-approved readable data, never native provider replay.
type Content struct{ Kind, Text string }

// Captures reports whether an expensive payload should be prepared at all.
func (p *Provider) Captures(kind string) bool {
	if p == nil {
		return false
	}
	switch kind {
	case "model_input":
		return p.content.ModelInput
	case "model_output":
		return p.content.ModelOutput
	case "tool_arguments":
		return p.content.ToolArguments
	case "tool_results":
		return p.content.ToolResults
	case "error":
		return p.content.Errors
	}
	return false
}

// Capture filters enabled content and bounds the resulting UTF-8 field.
func (p *Provider) Capture(ctx context.Context, kind, text string) (result string, keep bool) {
	if !p.Captures(kind) {
		return "", false
	}
	defer func() {
		if recover() != nil {
			result = ""
			keep = false
		}
	}()
	if p.content.Filter != nil {
		text, keep = p.content.Filter(ctx, Content{Kind: kind, Text: text})
		if !keep {
			return "", false
		}
	}
	limit := p.content.MaxBytesPerField
	if limit == 0 {
		limit = 4096
	}
	return boundedContent(text, limit), true
}

func boundedContent(text string, limit int) string {
	text = strings.ToValidUTF8(text, "\uFFFD")
	if len(text) > limit {
		text = text[:limit]
		for !utf8.ValidString(text) && len(text) > 0 {
			text = text[:len(text)-1]
		}
	}
	return text
}

// limitContent counts captured value bytes, preserving metadata and stable field priority.
func (p *Provider) limitContent(attributes ...map[string]string) {
	remaining := p.content.MaxBytesPerRecord
	for _, values := range attributes {
		var keys []string
		for key := range values {
			if strings.HasPrefix(key, "content.") {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		for _, key := range keys {
			values[key] = boundedContent(values[key], min(remaining, p.content.MaxBytesPerField))
			remaining -= len(values[key])
		}
	}
}

func (p *Provider) snapshot(s SpanSnapshot) SpanSnapshot {
	s = clone(s)
	p.limitContent(s.Operation.Attributes, s.Result.Attributes)
	return s
}
