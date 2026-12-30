package files

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/resource"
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
	Pattern    string  `json:"pattern" description:"Nonempty Go regex or literal text"`
	Mode       string  `json:"mode,omitempty" schema:"enum=content|files|count"`
	Path       string  `json:"path,omitempty" description:"Host path; relative to session working directory, default ."`
	Glob       *string `json:"glob,omitempty" description:"Relative file glob such as **/*.go" schema:"nullable=false"`
	Literal    bool    `json:"literal,omitempty"`
	IgnoreCase bool    `json:"ignore_case,omitempty"`
	Limit      *int    `json:"limit,omitempty" schema:"nullable=false,minimum=1,maximum=none"`
	Cursor     string  `json:"cursor,omitempty" description:"Opaque next_cursor from the previous page; keep other query arguments unchanged"`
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
	}{args.Pattern, args.Mode, scope, host, c.Files.WorkingDir() + paginationVersion(c), normalizedGlob, args.Literal, args.IgnoreCase, limit, hostResults, maxOutput, maxFile})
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

const defaultSearchOutputBytes = 64 << 10

var errSearchComplete = errors.New("search complete")

func searchOutputLimit(limit int) int {
	if limit == 0 {
		return defaultSearchOutputBytes
	}
	return limit
}

func searchResultLimit(requested *int, host, defaultLimit int) (int, error) {
	if host == 0 {
		host = defaultLimit
	}
	if host < 1 {
		return 0, fmt.Errorf("search result limit must be positive")
	}
	if requested == nil {
		return host, nil
	}
	if *requested < 1 {
		return 0, fmt.Errorf("limit must be positive")
	}
	return min(*requested, host), nil
}

type searchBudget struct{ remaining, count, used int }

// newSearchBudget reserves the complete result envelope. Search uses maximum-sized
// skip counters so late skips cannot overflow the serialized output budget.
func newSearchBudget(maxBytes int, envelope any) (searchBudget, error) {
	if maxBytes == 0 {
		maxBytes = defaultSearchOutputBytes
	}
	encoded, err := json.Marshal(envelope)
	if err != nil {
		return searchBudget{}, err
	}
	if maxBytes < len(encoded) {
		return searchBudget{}, fmt.Errorf("search output limit is too small for result metadata")
	}
	return searchBudget{remaining: maxBytes - len(encoded)}, nil
}

func (b *searchBudget) add(value any) bool {
	encoded, err := json.Marshal(value)
	if err != nil {
		return false
	}
	size := len(encoded)
	if b.count > 0 {
		size++
	}
	if size > b.remaining {
		return false
	}
	b.remaining -= size
	b.used += size
	b.count++
	return true
}
