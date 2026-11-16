package model

import (
	"encoding/json"
	"iter"
	"strings"
	"unicode/utf8"
)

// PreparedText retains immutable text in a reusable JSON representation. Its zero
// value is empty text. String decodes escaped text on demand without caching it.
type PreparedText struct {
	raw, quoted string
	length      int
	recipe      *textRecipe
}
type textRecipe struct{ parts []string }

// NewPreparedText prepares text once, retaining only its canonical representation.
// Invalid UTF-8 retains exact raw bytes and a recipe for JSON replacement escaping.
func NewPreparedText(raw string) PreparedText {
	p := PreparedText{length: len(raw)}
	if !utf8.ValidString(raw) {
		p.raw = raw
		p.recipe = &textRecipe{parts: invalidTextParts(raw)}
	} else if strings.IndexFunc(raw, func(r rune) bool { return r < 32 || r == '"' || r == '\\' || r == '\u2028' || r == '\u2029' }) < 0 {
		p.raw = raw
	} else {
		p.quoted = quoteText(raw)
	}
	return p
}
func quoteText(raw string) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(raw)
	return strings.TrimSuffix(b.String(), "\n")
}
func invalidTextParts(raw string) []string {
	parts := []string{`"`}
	start := 0
	for i := 0; i < len(raw); {
		r, n := utf8.DecodeRuneInString(raw[i:])
		if r < 32 || r == '"' || r == '\\' || r == '\u2028' || r == '\u2029' || r == utf8.RuneError && n == 1 {
			if i > start {
				parts = append(parts, raw[start:i])
			}
			quoted := quoteText(raw[i : i+n])
			parts = append(parts, quoted[1:len(quoted)-1])
			start = i + n
		}
		i += n
	}
	if start < len(raw) {
		parts = append(parts, raw[start:])
	}
	return append(parts, `"`)
}

// String returns the original text. Escaped canonical text requires decoding.
func (p PreparedText) String() string {
	if p.quoted == "" {
		return p.raw
	}
	var raw string
	_ = json.Unmarshal([]byte(p.quoted), &raw)
	return raw
}

// Len returns the original text's byte length without decoding it.
func (p PreparedText) Len() int { return p.length }

// Empty reports whether the original text is empty.
func (p PreparedText) Empty() bool { return p.length == 0 }

// Equal compares original text values without decoding canonical representations.
func (p PreparedText) Equal(other PreparedText) bool {
	return p.raw == other.raw && p.quoted == other.quoted
}

// JSONParts yields immutable spans forming one JSON string, including quotes.
// The spans remain valid independently of this value and may be shared by requests.
func (p PreparedText) JSONParts() iter.Seq[string] {
	return func(yield func(string) bool) {
		if p.quoted != "" {
			yield(p.quoted)
			return
		}
		if p.recipe != nil {
			for _, part := range p.recipe.parts {
				if !yield(part) {
					return
				}
			}
			return
		}
		if !yield(`"`) {
			return
		}
		if p.raw != "" && !yield(p.raw) {
			return
		}
		yield(`"`)
	}
}

// MarshalJSON returns an independently owned encoding of the text.
func (p PreparedText) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	for part := range p.JSONParts() {
		b.WriteString(part)
	}
	return []byte(b.String()), nil
}
