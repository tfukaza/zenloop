package builtin

// Matching tiers and typographic normalization are adapted from OpenCode:
// https://github.com/anomalyco/opencode/blob/9a611d36b971276778ae1118e72a363976a21a53/packages/core/src/tool/plugin/edit.ts
// See LICENSE.opencode for the upstream MIT notice.

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

type editMatch struct{ start, end int }
type editLine struct {
	text, ending string
	start, end   int
}

func splitEditLines(text string) []editLine {
	var lines []editLine
	for start := 0; start < len(text); {
		end := strings.IndexByte(text[start:], '\n')
		if end < 0 {
			lines = append(lines, editLine{text: text[start:], start: start, end: len(text)})
			break
		}
		end += start + 1
		body := text[start : end-1]
		ending := "\n"
		if strings.HasSuffix(body, "\r") {
			body = strings.TrimSuffix(body, "\r")
			ending = "\r\n"
		}
		lines = append(lines, editLine{text: body, ending: ending, start: start, end: end})
		start = end
	}
	return lines
}

func normalizeEditRune(r rune) rune {
	switch r {
	case '‘', '’', '‚', '‛':
		return '\''
	case '“', '”', '„', '‟':
		return '"'
	case '‐', '‑', '‒', '–', '—', '―', '−':
		return '-'
	case '\u00a0', '\u2002', '\u2003', '\u2004', '\u2005', '\u2006', '\u2007', '\u2008', '\u2009', '\u200a', '\u202f', '\u205f', '\u3000':
		return ' '
	}
	return r
}

type editView struct {
	text      string
	positions []int
}

// makeEditView maps normalized byte boundaries back to source byte boundaries,
// including CRLF and multi-byte punctuation that normalizes to one ASCII byte.
func makeEditView(source string, typography bool) editView {
	var b strings.Builder
	positions := make([]int, 0, len(source)+1)
	for offset := 0; offset < len(source); {
		r, width := utf8.DecodeRuneInString(source[offset:])
		if r == '\r' && offset+1 < len(source) && source[offset+1] == '\n' {
			r = '\n'
			width = 2
		}
		if typography {
			r = normalizeEditRune(r)
		}
		encoded := string(r)
		b.WriteString(encoded)
		for j := range len(encoded) {
			positions = append(positions, offset+min(j, width-1))
		}
		offset += width
	}
	positions = append(positions, len(source))
	return editView{text: b.String(), positions: positions}
}

func literalEditMatches(source, search string) []editMatch {
	var matches []editMatch
	for offset := 0; offset <= len(source)-len(search); {
		index := strings.Index(source[offset:], search)
		if index < 0 {
			break
		}
		start := offset + index
		end := start + len(search)
		matches = append(matches, editMatch{start: start, end: end})
		offset = start + 1
	}
	return matches
}

func findEditMatches(source, search string, typography bool) []editMatch {
	view := makeEditView(source, typography)
	wanted := makeEditView(search, typography).text
	var matches []editMatch
	for offset := 0; offset <= len(view.text)-len(wanted); {
		i := strings.Index(view.text[offset:], wanted)
		if i < 0 {
			break
		}
		start := offset + i
		end := start + len(wanted)
		matches = append(matches, editMatch{start: view.positions[start], end: view.positions[end]})
		offset = start + 1
	}
	return matches
}

func findTrimmedEditMatches(ctx context.Context, source, search string) ([]editMatch, error) {
	lines := splitEditLines(source)
	wanted := splitEditLines(search)
	var matches []editMatch
	for i := 0; i+len(wanted) <= len(lines); i++ {
		matched := true
		for j, line := range wanted {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if normalizedEditLine(lines[i+j].text, 3) != normalizedEditLine(line.text, 3) {
				matched = false
				break
			}
		}
		last := lines[i+len(wanted)-1]
		if !matched || strings.HasSuffix(search, "\n") && last.ending == "" {
			continue
		}
		end := last.end
		if !strings.HasSuffix(search, "\n") {
			end -= len(last.ending)
		}
		matches = append(matches, editMatch{start: lines[i].start, end: end})
	}
	return matches, nil
}

func replaceEditText(ctx context.Context, source, old, replacement string, all bool, maxBytes int64) (string, int, error) {
	matches := literalEditMatches(source, old)
	if len(matches) == 0 {
		matches = findEditMatches(source, old, false)
	}
	if len(matches) == 0 {
		matches = findEditMatches(source, old, true)
	}
	if len(matches) == 0 {
		var err error
		matches, err = findTrimmedEditMatches(ctx, source, old)
		if err != nil {
			return "", 0, err
		}
	}
	if len(matches) == 0 {
		return "", 0, fmt.Errorf("old_string not found; reread the file and include exact surrounding context")
	}
	if len(matches) > 1 && !all {
		return "", 0, fmt.Errorf("ambiguous old_string: %d matches; add surrounding context or use replace_all", len(matches))
	}
	var b strings.Builder
	previous := 0
	count := 0
	fallback := lineEnding(source)
	for _, match := range matches {
		if err := ctx.Err(); err != nil {
			return "", 0, err
		}
		if match.start < previous {
			continue
		}
		count++
		b.WriteString(source[previous:match.start])
		next := replacement
		if match.end == len(source) && !strings.HasSuffix(source, "\n") {
			next = preserveFinalNewline(source, next)
		}
		b.WriteString(editReplacement(source[match.start:match.end], next, fallback))
		candidate := b.String()
		if match.end == len(source) {
			candidate = preserveFinalNewline(source, candidate)
		}
		if int64(len(candidate)) > maxBytes {
			return "", 0, fmt.Errorf("result exceeds limit of %d bytes", maxBytes)
		}
		previous = match.end
	}
	b.WriteString(source[previous:])
	return b.String(), count, nil
}

// editReplacement retains endings for reused lines, then changed lines in place;
// additional lines inherit the affected region's ending or the file's fallback.
func editReplacement(region, replacement, fallback string) string {
	if !strings.Contains(region, "\n") && !strings.Contains(replacement, "\n") {
		return replacement
	}
	if strings.Contains(region, "\n") {
		fallback = lineEnding(region)
	}
	before := splitEditLines(region)
	endings := make(map[string][]string, len(before))
	for _, line := range before {
		endings[line.text] = append(endings[line.text], line.ending)
	}
	after := strings.Split(strings.ReplaceAll(replacement, "\r\n", "\n"), "\n")
	var b strings.Builder
	for i, line := range after {
		b.WriteString(line)
		if i == len(after)-1 {
			break
		}
		ending := fallback
		if i < len(before) && before[i].ending != "" {
			ending = before[i].ending
		}
		if values := endings[line]; len(values) > 0 {
			if values[0] != "" {
				ending = values[0]
			}
			endings[line] = values[1:]
		}
		b.WriteString(ending)
	}
	return b.String()
}

func normalizedEditLine(line string, tier int) string {
	if tier >= 1 {
		line = strings.TrimRightFunc(line, unicode.IsSpace)
	}
	if tier == 2 || tier == 4 {
		line = strings.TrimLeftFunc(line, unicode.IsSpace)
	}
	if tier >= 3 {
		line = strings.Map(normalizeEditRune, line)
	}
	return line
}
