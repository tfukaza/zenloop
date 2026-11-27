package builtin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/resource"

	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

const (
	SearchName        = "search"
	SearchDescription = "Search host text files with Go regular expressions, or literal=true. mode is content (default: matching lines), files (paths with matches), or count (matching lines per file, not occurrences). path defaults to the session working directory; absolute paths, parent paths, and explicit file symlinks are allowed. glob filters names relative to the selected directory. Hidden and ignored files and .git metadata are included. Symlinks are followed, ancestor directory cycles are skipped. Special files, binary/invalid UTF-8 and oversized files are skipped. Results use deterministic directory order. Host caps bound entries, serialized bytes and input file size. Filesystem errors preserve earlier results with truncated=true. Continue with cursor=next_cursor and the same query arguments; pages are exact on unchanged files and best effort after changes."
)

type Search struct {
	MaxResults, MaxOutputBytes int
	MaxFileBytes               int64
}

type SearchInput struct {
	Pattern    string  `json:"pattern"`
	Mode       string  `json:"mode"`
	Path       string  `json:"path"`
	Glob       *string `json:"glob"`
	Literal    bool    `json:"literal"`
	IgnoreCase bool    `json:"ignore_case"`
	Limit      *int    `json:"limit"`
	Cursor     string  `json:"cursor"`
}

// SearchOutput contains only the active mode's result array. Truncated reports
// omitted entries, oversized files, or an error that left the search incomplete.
// NextCursor resumes after the last returned entry. Skip counters describe this
// call; continuation revisits the current file but skips earlier file contents.
type SearchOutput struct {
	Mode          string        `json:"mode"`
	Matches       []SearchMatch `json:"matches,omitzero"`
	Paths         []string      `json:"paths,omitzero"`
	Counts        []SearchCount `json:"counts,omitzero"`
	Truncated     bool          `json:"truncated"`
	SkippedBinary int           `json:"skipped_binary"`
	SkippedLarge  int           `json:"skipped_large"`
	NextCursor    *string       `json:"next_cursor"`
}

func (g Search) Run(c tool.Context, args SearchInput) (*SearchOutput, error) {

	if err := c.Err(); err != nil {
		return nil, err
	}
	if args.Pattern == "" {
		return nil, fmt.Errorf("pattern must not be empty")
	}
	if args.Mode == "" {
		args.Mode = "content"
	}
	out := SearchOutput{Mode: args.Mode}
	switch args.Mode {
	case "content":
		out.Matches = []SearchMatch{}
	case "files":
		out.Paths = []string{}
	case "count":
		out.Counts = []SearchCount{}
	default:
		return nil, fmt.Errorf("invalid search mode %q", args.Mode)
	}
	pattern := args.Pattern
	if args.Literal {
		pattern = regexp.QuoteMeta(pattern)
	}
	if args.IgnoreCase {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("invalid search pattern: %w", err)
	}
	var filter *searchGlob
	if args.Glob != nil {
		compiled, err := compileSearchGlob(*args.Glob)
		if err != nil {
			return nil, err
		}
		filter = &compiled
	}
	limit, err := searchResultLimit(args.Limit, g.MaxResults, 200)
	if err != nil {
		return nil, err
	}
	maxFile := g.MaxFileBytes
	if maxFile == 0 {
		maxFile = workspace.DefaultMaxReadBytes
	}
	if maxFile < 1 || maxFile == math.MaxInt64 {
		return nil, fmt.Errorf("invalid search file-size limit")
	}
	if c.Files == nil {
		return nil, fmt.Errorf("search requires a session working directory")
	}
	scope := args.Path
	if scope == "" {
		scope = "."
	}
	host, err := c.Files.Resolve(scope)
	if resource.IsURI(scope) {
		host = scope
		err = nil
	}
	if err != nil {
		return nil, err
	}
	hostResults, err := searchResultLimit(nil, g.MaxResults, 200)
	if err != nil {
		return nil, err
	}
	maxOutput := searchOutputLimit(g.MaxOutputBytes)
	var normalizedGlob *string
	if filter != nil {
		value := strings.Join(filter.segments, "/")
		normalizedGlob = &value
	}
	key, err := pageQueryKey("search", struct {
		Pattern, Mode, Scope, Host, WorkingDir string
		Glob                                   *string
		Literal, IgnoreCase                    bool
		Limit, HostResults, OutputBytes        int
		FileBytes                              int64
	}{args.Pattern, args.Mode, scope, host, c.Files.WorkingDir() + resourceVersion(c), normalizedGlob, args.Literal, args.IgnoreCase, limit, hostResults, maxOutput, maxFile})
	if err != nil {
		return nil, err
	}
	var after *searchPosition
	if args.Cursor != "" {
		after = new(searchPosition)
		if err := decodePageCursor(args.Cursor, "search", key, after); err != nil {
			return nil, err
		}
		if err := after.validate(args.Mode == "content"); err != nil {
			return nil, err
		}
	}
	reserve := out
	reserve.SkippedBinary, reserve.SkippedLarge = math.MaxInt, math.MaxInt
	budget, err := newSearchBudget(maxOutput, reserve)
	if err != nil {
		return nil, err
	}
	var positions []searchPosition
	hasMore := false
	scan := searchScanner{reader: bufio.NewReaderSize(nil, 32<<10), maxBytes: maxFile}
	visit := func(name, relative string) error {
		filterName := relative
		if filterName == "" {
			filterName = filepath.Base(name)
		}
		if filter != nil && !filter.matches(filepath.ToSlash(filterName)) {
			return nil
		}
		var file fs.File
		var err error
		if resource.IsURI(name) {
			file, err = c.Resources.Open(name)
		} else {
			file, err = c.Files.OpenRead(name)
		}
		if err != nil {
			return err
		}
		display := filepath.ToSlash(searchPath(scope, relative))
		if resource.IsURI(name) {
			display = name
		}
		nextBudget := budget
		var matches []SearchMatch
		nextPositions := positions
		found := 0
		omitted := false
		binary, large, readErr := scan.scan(c.Context, file, func(number int, line []byte) {
			if omitted || args.Mode == "files" && found > 0 {
				return
			}
			if args.Mode == "content" && after != nil && filepath.ToSlash(relative) == after.Path && number <= after.Line {
				return
			}
			if !re.Match(line) {
				return
			}
			found++
			if args.Mode != "content" || omitted {
				return
			}
			if len(line) > nextBudget.remaining {
				omitted = true
				return
			}
			match := SearchMatch{Path: display, Line: number, Text: string(line)}
			if len(out.Matches)+len(matches) == limit || !nextBudget.add(match) {
				omitted = true
				return
			}
			matches = append(matches, match)
			nextPositions = append(nextPositions, searchPosition{Path: filepath.ToSlash(relative), Line: number})
		})
		if err := errors.Join(readErr, file.Close()); err != nil {
			return err
		}
		if large {
			out.SkippedLarge++
			out.Truncated = true
			return nil
		}
		if binary {
			out.SkippedBinary++
			return nil
		}
		switch args.Mode {
		case "content":
			out.Matches = append(out.Matches, matches...)
			positions = nextPositions
			budget = nextBudget
		case "files":
			if found > 0 {
				if len(out.Paths) == limit || !nextBudget.add(display) {
					omitted = true
				} else {
					out.Paths = append(out.Paths, display)
					positions = append(positions, searchPosition{Path: filepath.ToSlash(relative)})
					budget = nextBudget
				}
			}
		case "count":
			if found > 0 {
				entry := SearchCount{Path: display, Count: found}
				if len(out.Counts) == limit || !nextBudget.add(entry) {
					omitted = true
				} else {
					out.Counts = append(out.Counts, entry)
					positions = append(positions, searchPosition{Path: filepath.ToSlash(relative)})
					budget = nextBudget
				}
			}
		}
		if omitted {
			hasMore = true
			out.Truncated = true
			return errSearchComplete
		}
		return nil
	}
	err = walkResourceOrHost(c, host, after, args.Mode == "content", visit)
	if errors.Is(err, errSearchComplete) {
		err = nil
	}
	err = errors.Join(err, c.Err())
	if err != nil {
		out.Truncated = true
	}
	if hasMore && err == nil {
		envelope := out
		switch args.Mode {
		case "content":
			envelope.Matches = []SearchMatch{}
		case "files":
			envelope.Paths = []string{}
		case "count":
			envelope.Counts = []SearchCount{}
		}
		metadata, encodeErr := json.Marshal(envelope)
		if encodeErr != nil {
			return nil, encodeErr
		}
		encodedSize := len(metadata) + budget.used
		for len(positions) > 0 {
			if err := positions[len(positions)-1].validate(args.Mode == "content"); err != nil {
				return nil, err
			}
			cursor, encodeErr := encodePageCursor("search", key, positions[len(positions)-1])
			if encodeErr != nil {
				return nil, encodeErr
			}
			// The quoted base64 cursor replaces the four-byte JSON null.
			if encodedSize+len(cursor)-2 <= maxOutput {
				out.NextCursor = &cursor
				return &out, nil
			}
			var removed any
			switch args.Mode {
			case "content":
				removed = out.Matches[len(out.Matches)-1]
				out.Matches = out.Matches[:len(out.Matches)-1]
			case "files":
				removed = out.Paths[len(out.Paths)-1]
				out.Paths = out.Paths[:len(out.Paths)-1]
			case "count":
				removed = out.Counts[len(out.Counts)-1]
				out.Counts = out.Counts[:len(out.Counts)-1]
			}
			encoded, encodeErr := json.Marshal(removed)
			if encodeErr != nil {
				return nil, encodeErr
			}
			encodedSize -= len(encoded)
			if len(positions) > 1 {
				encodedSize--
			}
			positions = positions[:len(positions)-1]
		}
		out.NextCursor = nil
		return &out, fmt.Errorf("matching entry and continuation exceed output limit; narrow the query or increase the host output limit")
	}
	return &out, err
}

// SearchMatch identifies one matching source line without its line terminator.
type SearchMatch struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

// SearchCount counts matching lines in one file, independently of occurrences.
type SearchCount struct {
	Path  string `json:"path"`
	Count int    `json:"count"`
}

// searchScanner stages matching data in its caller until the complete file has
// passed validation. Its line buffer is reused across files and bounded by maxBytes.
type searchScanner struct {
	reader   *bufio.Reader
	line     []byte
	maxBytes int64
}

func (s *searchScanner) scan(ctx context.Context, file io.Reader, match func(int, []byte)) (binary, large bool, err error) {
	s.reader.Reset(file)
	s.line = s.line[:0]
	total := int64(0)
	number := 0
	for {
		if err := ctx.Err(); err != nil {
			return false, false, err
		}
		fragment, readErr := s.reader.ReadSlice('\n')
		total += int64(len(fragment))
		if total > s.maxBytes {
			return false, true, nil
		}
		if readErr != nil && readErr != bufio.ErrBufferFull && readErr != io.EOF {
			return false, false, readErr
		}
		if readErr == bufio.ErrBufferFull {
			s.line = append(s.line, fragment...)
			continue
		}
		line := fragment
		if len(s.line) > 0 {
			s.line = append(s.line, fragment...)
			line = s.line
		}
		if len(line) > 0 {
			number++
			if bytes.IndexByte(line, 0) >= 0 || !utf8.Valid(line) {
				binary = true
			}
			if !binary {
				if line[len(line)-1] == '\n' {
					line = line[:len(line)-1]
					line = bytes.TrimSuffix(line, []byte{'\r'})
				}
				match(number, line)
			}
		}
		s.line = s.line[:0]
		if readErr == io.EOF {
			return binary, false, nil
		}
	}
}

// walkHostSearch follows symlinks and skips only ancestor directory cycles.
func walkHostSearch(ctx context.Context, scope string, visit func(string, string) error) error {
	return walkHostSearchAfter(ctx, scope, nil, false, visit)
}

func walkHostSearchAfter(ctx context.Context, scope string, after *searchPosition, includeCurrent bool, visit func(string, string) error) error {
	var ancestors []os.FileInfo
	var walk func(string, string) error
	walk = func(name, relative string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if relative != "" && after != nil {
			position := filepath.ToSlash(relative)
			if compareSearchPaths(position, after.Path) < 0 && !strings.HasPrefix(after.Path, position+"/") {
				return nil
			}
			if position == after.Path && !includeCurrent {
				return nil
			}
		}
		info, err := os.Stat(name)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			if info.Mode().IsRegular() {
				if after != nil && filepath.ToSlash(relative) == after.Path && !includeCurrent {
					return nil
				}
				return visit(name, relative)
			}
			if relative == "" {
				return fmt.Errorf("%s is not a regular file or directory", name)
			}
			return nil
		}
		for _, ancestor := range ancestors {
			if os.SameFile(info, ancestor) {
				return nil
			}
		}
		ancestors = append(ancestors, info)
		defer func() { ancestors = ancestors[:len(ancestors)-1] }()
		entries, err := os.ReadDir(name)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := walk(searchPath(name, entry.Name()), searchPath(relative, entry.Name())); err != nil {
				return err
			}
		}
		return ctx.Err()
	}
	return walk(scope, "")
}

func walkResourceOrHost(c tool.Context, scope string, after *searchPosition, includeCurrent bool, visit func(string, string) error) error {
	if !resource.IsURI(scope) {
		return walkHostSearchAfter(c, scope, after, includeCurrent, visit)
	}
	if c.Resources == nil {
		return fmt.Errorf("resource catalog unavailable")
	}
	info, err := c.Resources.Stat(scope)
	var names []string
	if err == nil && !info.IsDir() {
		names = []string{scope}
	} else {
		names, err = c.Resources.Paths(scope, false)
	}
	if err != nil {
		return err
	}
	sort.Slice(names, func(i, j int) bool { return compareSearchPaths(names[i], names[j]) < 0 })
	prefix := scope
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	for _, name := range names {
		if err := c.Err(); err != nil {
			return err
		}
		relative := strings.TrimPrefix(name, prefix)
		if name == scope {
			relative = filepath.Base(scope)
		}
		if after != nil {
			order := compareSearchPaths(relative, after.Path)
			if order < 0 || order == 0 && !includeCurrent {
				continue
			}
		}
		if err := visit(name, relative); err != nil {
			return err
		}
	}
	return nil
}
