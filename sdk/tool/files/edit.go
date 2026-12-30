package files

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

const (
	EditFileName        = "edit"
	EditFileDescription = `Edit one existing UTF-8 file using a session-relative or absolute path. Supply either old_string and new_string (optionally replace_all), or patch; never mix them. Read the file first and omit read-output line-number prefixes.
Search/replace requires nonempty old_string. An exact match wins; otherwise matching tolerates typographic quote/dash/space variants, then trailing whitespace on lines. Multiple matches fail unless replace_all is true. Add surrounding context or reread the file after a miss.
patch accepts exactly one *** Update File: <path> section inside *** Begin Patch and *** End Patch. The header must match path. Use @@ hunks with space-prefixed context, - removals, + additions, optional @@ context anchors and *** End of File. Hunks match forward, trying exact lines, trailing whitespace, indentation, then typographic normalization; ambiguous hunks fail. Pure additions need context or an EOF marker. Add/Delete/Move operations, other files, and standard unified-diff headers are unsupported.
The entire edit is validated before writing. Existing permissions, BOM, unchanged text, line endings, and final-newline state are preserved. I/O errors can have partial effects; external writers are not coordinated.
Example patch: *** Begin Patch
*** Update File: main.go
@@
-return oldValue
+return newValue
*** End Patch`
)

type EditFile struct{ MaxBytes int64 }

// EditFileInput selects one edit of Path: either a search/replace of Old with New,
// optionally for All matches, or a single-file Patch. The two forms cannot be mixed.
type EditFileInput struct {
	Path  string  `json:"path" description:"Existing session-relative or absolute file path"`
	Old   *string `json:"old_string,omitempty" description:"Text to find; supply with new_string instead of patch" schema:"nullable=false"`
	New   *string `json:"new_string,omitempty" description:"Replacement text; may be empty" schema:"nullable=false"`
	All   *bool   `json:"replace_all,omitempty" description:"Replace every matching occurrence; search/replace only; default false" schema:"nullable=false"`
	Patch *string `json:"patch,omitempty" description:"Single-file apply_patch-style update, instead of old_string/new_string" schema:"nullable=false"`
}

// EditFileOutput describes a successful file edit. EditsApplied counts search
// replacements or changed patch hunks. BytesWritten includes any UTF-8 BOM.
type EditFileOutput struct {
	Path         string `json:"path"`
	EditsApplied int    `json:"edits_applied"`
	BytesWritten int    `json:"bytes_written"`
}

func (e EditFile) Run(c tool.Context, args EditFileInput) (*EditFileOutput, error) {
	if resource.IsURI(args.Path) {
		return nil, fmt.Errorf("resource namespaces are read-only")
	}
	if args.Patch != nil && (args.Old != nil || args.New != nil || args.All != nil) {
		return nil, fmt.Errorf("supply either old_string/new_string or patch")
	}
	if args.Patch == nil {
		if args.Old == nil || args.New == nil {
			return nil, fmt.Errorf("old_string and new_string are required when patch is absent")
		}
		if *args.Old == "" {
			return nil, fmt.Errorf("old_string must not be empty")
		}
		if *args.Old == *args.New {
			return nil, fmt.Errorf("no changes: old_string and new_string are identical")
		}
	}
	var hunks []editHunk
	if args.Patch != nil {
		var err error
		hunks, err = parseEditPatch(args.Path, *args.Patch)
		if err != nil {
			return nil, err
		}
	}
	count := 0
	maxBytes := e.MaxBytes
	if maxBytes == 0 {
		maxBytes = workspace.DefaultMaxReadBytes
	}
	n, err := c.Files.UpdateText(c, args.Path, e.MaxBytes, func(before string) (string, error) {
		var after string
		var err error
		if args.Patch != nil {
			after, count, err = applyEditPatch(c, before, hunks, maxBytes)
		} else {
			after, count, err = replaceEditText(c, before, *args.Old, *args.New, args.All != nil && *args.All, maxBytes)
		}
		if err != nil {
			return "", err
		}
		after = preserveFinalNewline(before, after)
		if strings.HasPrefix(before, "\ufeff") && !strings.HasPrefix(after, "\ufeff") {
			after = "\ufeff" + after
		}
		if before == after {
			return "", fmt.Errorf("no changes to apply")
		}
		return after, nil
	})
	if err != nil {
		return nil, err
	}
	return &EditFileOutput{Path: args.Path, EditsApplied: count, BytesWritten: n}, nil
}

// Describe selects edit guidance for the current model.
func (e EditFile) Describe(c tool.DescriptionContext) (string, error) {
	id := ""
	if c.Agent != nil && c.Agent.Parameters.Model != nil {
		id = strings.ToLower(c.Agent.Parameters.Model.ModelID())
	}
	preference := "Prefer old_string/new_string search/replace for this model."
	if strings.Contains(id, "gpt-") && !strings.Contains(id, "gpt-4") && !strings.Contains(id, "oss") {
		preference = "Prefer patch for this model."
	}
	return preference + "\n" + EditFileDescription, nil
}

func preserveFinalNewline(before, after string) string {
	if strings.HasSuffix(before, "\n") {
		if !strings.HasSuffix(after, "\n") {
			after += lineEnding(before)
		}
	} else if strings.HasSuffix(after, "\n") {
		for strings.HasSuffix(after, "\n") {
			after = strings.TrimSuffix(strings.TrimSuffix(after, "\n"), "\r")
		}
	}
	return after
}

func lineEnding(text string) string {
	crlf := strings.Count(text, "\r\n")
	if crlf > strings.Count(text, "\n")-crlf {
		return "\r\n"
	}
	return "\n"
}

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
