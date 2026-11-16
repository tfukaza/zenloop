package builtin

// Patch markers and matching tiers are adapted from OpenCode:
// https://github.com/anomalyco/opencode/blob/9a611d36b971276778ae1118e72a363976a21a53/packages/util/src/patch.ts
// This implementation only accepts single-file updates and rejects ambiguity.
// See LICENSE.opencode for the upstream MIT notice.

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

type editPatchLine struct {
	kind byte
	text string
}
type editHunk struct {
	anchor string
	eof    bool
	lines  []editPatchLine
}

var unifiedEditHunk = regexp.MustCompile(`^@@ -[0-9]+(?:,[0-9]+)? \+[0-9]+(?:,[0-9]+)? @@`)

func parseEditPatch(path, patch string) ([]editHunk, error) {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(patch, "\r\n", "\n")), "\n")
	if len(lines) < 3 || lines[0] != "*** Begin Patch" || lines[len(lines)-1] != "*** End Patch" {
		return nil, fmt.Errorf("patch must begin with *** Begin Patch and end with *** End Patch")
	}
	if !strings.HasPrefix(lines[1], "*** Update File: ") {
		return nil, fmt.Errorf("unsupported patch operation; expected one *** Update File section")
	}
	if strings.TrimPrefix(lines[1], "*** Update File: ") != path {
		return nil, fmt.Errorf("patch header path must match path %q", path)
	}
	var hunks []editHunk
	for i := 2; i < len(lines)-1; i++ {
		line := lines[i]
		if unifiedEditHunk.MatchString(line) {
			return nil, fmt.Errorf("unsupported unified-diff hunk at line %d", i+1)
		}
		if line == "@@" || strings.HasPrefix(line, "@@ ") {
			if len(hunks) > 0 && len(hunks[len(hunks)-1].lines) == 0 {
				return nil, fmt.Errorf("empty patch hunk %d", len(hunks))
			}
			anchor := ""
			if line != "@@" {
				anchor = strings.TrimPrefix(line, "@@ ")
			}
			hunks = append(hunks, editHunk{anchor: anchor})
			continue
		}
		if strings.HasPrefix(line, "*** ") && line != "*** End of File" {
			return nil, fmt.Errorf("unsupported patch operation at line %d", i+1)
		}
		if len(hunks) == 0 {
			return nil, fmt.Errorf("expected @@ before patch body at line %d", i+1)
		}
		hunk := &hunks[len(hunks)-1]
		if hunk.eof {
			return nil, fmt.Errorf("unexpected content after EOF marker in hunk %d", len(hunks))
		}
		if line == "*** End of File" {
			hunk.eof = true
			continue
		}
		if len(line) == 0 || !strings.ContainsRune(" +-", rune(line[0])) {
			return nil, fmt.Errorf("invalid patch body at line %d; use space, - or + prefixes", i+1)
		}
		hunk.lines = append(hunk.lines, editPatchLine{kind: line[0], text: line[1:]})
	}
	if len(hunks) == 0 {
		return nil, fmt.Errorf("empty patch")
	}
	for i, hunk := range hunks {
		changed, context := false, false
		for _, line := range hunk.lines {
			changed = changed || line.kind != ' '
			context = context || line.kind != '+'
		}
		if !changed {
			return nil, fmt.Errorf("no changes in patch hunk %d", i+1)
		}
		if !context && hunk.anchor == "" && !hunk.eof {
			return nil, fmt.Errorf("pure insertion in hunk %d needs context or an EOF marker", i+1)
		}
	}
	return hunks, nil
}

func seekEditLines(ctx context.Context, lines []editLine, pattern []string, start int, eof bool) (int, error) {
	for _, tier := range []int{0, 1, 2, 4} {
		found := -1
		from, to := start, len(lines)-len(pattern)
		if eof {
			from = to
		}
		for i := from; i >= start && i <= to; i++ {
			matched := true
			for j, line := range pattern {
				if err := ctx.Err(); err != nil {
					return -1, err
				}
				if normalizedEditLine(lines[i+j].text, tier) != normalizedEditLine(line, tier) {
					matched = false
					break
				}
			}
			if !matched {
				continue
			}
			if found != -1 {
				return -1, fmt.Errorf("ambiguous patch context; add surrounding context")
			}
			found = i
		}
		if found != -1 {
			return found, nil
		}
	}
	return -1, fmt.Errorf("patch context not found; reread the file and include surrounding context")
}

func applyEditPatch(ctx context.Context, source string, hunks []editHunk, maxBytes int64) (string, int, error) {
	bom := ""
	if strings.HasPrefix(source, "\ufeff") {
		bom = "\ufeff"
		source = strings.TrimPrefix(source, bom)
	}
	lines := splitEditLines(source)
	var b strings.Builder
	b.WriteString(bom)
	cursor, previous := 0, 0
	fallback := lineEnding(source)
	for i, hunk := range hunks {
		if hunk.anchor != "" {
			anchor, err := seekEditLines(ctx, lines, []string{hunk.anchor}, cursor, false)
			if err != nil {
				return "", 0, fmt.Errorf("hunk %d anchor: %w", i+1, err)
			}
			cursor = anchor + 1
		}
		var old []string
		for _, line := range hunk.lines {
			if line.kind != '+' {
				old = append(old, line.text)
			}
		}
		start := cursor
		if len(old) == 0 {
			if hunk.eof {
				start = len(lines)
			}
		} else {
			var err error
			start, err = seekEditLines(ctx, lines, old, cursor, hunk.eof)
			if err != nil {
				return "", 0, fmt.Errorf("hunk %d: %w", i+1, err)
			}
		}
		byteStart := len(source)
		if start < len(lines) {
			byteStart = lines[start].start
		}
		b.WriteString(source[previous:byteStart])
		if len(old) == 0 && b.Len() > len(bom) && !strings.HasSuffix(b.String(), "\n") {
			b.WriteString(fallback)
		}
		finalWithoutNewline := i == len(hunks)-1 && start+len(old) == len(lines) && !strings.HasSuffix(source, "\n")
		b.WriteString(renderEditHunk(source, lines, start, hunk, fallback, finalWithoutNewline))
		candidate := b.String()
		if start+len(old) == len(lines) {
			candidate = preserveFinalNewline(source, candidate)
		}
		if int64(len(candidate)) > maxBytes {
			return "", 0, fmt.Errorf("result exceeds limit of %d bytes", maxBytes)
		}
		cursor = start + len(old)
		previous = byteStart
		if len(old) > 0 {
			previous = lines[cursor-1].end
		}
	}
	b.WriteString(source[previous:])
	return b.String(), len(hunks), nil
}

func renderEditHunk(source string, lines []editLine, start int, hunk editHunk, fallback string, finalWithoutNewline bool) string {
	var b strings.Builder
	index := start
	for i := 0; i < len(hunk.lines); {
		if hunk.lines[i].kind == ' ' {
			line := lines[index]
			b.WriteString(source[line.start:line.end])
			index++
			i++
			continue
		}
		var removed, added strings.Builder
		for i < len(hunk.lines) && hunk.lines[i].kind != ' ' {
			line := hunk.lines[i]
			if line.kind == '-' {
				old := lines[index]
				removed.WriteString(source[old.start:old.end])
				index++
			} else {
				added.WriteString(line.text)
				added.WriteByte('\n')
			}
			i++
		}
		if added.Len() > 0 && b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteString(fallback)
		}
		replacement := added.String()
		if finalWithoutNewline && i == len(hunk.lines) {
			replacement = preserveFinalNewline("", replacement)
		}
		b.WriteString(editReplacement(removed.String(), replacement, fallback))
	}
	return b.String()
}
