package files

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/tool"
)

const (
	GlobName        = "glob"
	GlobDescription = "Find regular files with an absolute or relative glob pattern: *, ?, character classes, and whole-segment ** for zero or more directory levels. path is an absolute or session-relative directory (default .); absolute patterns override it. Results retain absolute or session-relative paths in deterministic directory order. Hidden and ignored files and .git metadata are included. Symlinks are followed; ancestor directory cycles and special files are skipped. limit is capped by host policy; results report truncation and next_cursor. Continue with cursor and the same query arguments; pages are exact on unchanged files and best effort after changes."
)

type Glob struct{ MaxResults, MaxOutputBytes int }

type GlobInput struct {
	Pattern string `json:"pattern" description:"Glob pattern, for example **/*.go or /tmp/**/*.go"`
	Path    string `json:"path,omitempty" description:"Absolute or session-relative directory; default ."`
	Limit   *int   `json:"limit,omitempty" description:"Maximum paths; default and host cap 1,000 unless configured otherwise" schema:"nullable=false,minimum=1,maximum=none"`
	Cursor  string `json:"cursor,omitempty" description:"Opaque next_cursor from the previous page; keep other query arguments unchanged"`
}

// GlobOutput lists absolute or session-relative paths in sorted-directory traversal order.
// Truncated reports omitted paths or incomplete traversal. NextCursor resumes
// after the last returned path without retaining directory or result state.
type GlobOutput struct {
	Paths      []string `json:"paths"`
	Truncated  bool     `json:"truncated"`
	NextCursor *string  `json:"next_cursor"`
}

func (g Glob) Run(c tool.Context, args GlobInput) (*GlobOutput, error) {

	if err := c.Err(); err != nil {
		return nil, err
	}
	scope := args.Path
	if scope == "" {
		scope = "."
	}
	pattern := filepath.ToSlash(args.Pattern)
	if resource.IsURI(pattern) {
		scheme, tail, _ := strings.Cut(pattern, "://")
		scope = scheme + "://"
		pattern = tail
	}
	if pattern == "" {
		return nil, fmt.Errorf("glob pattern must be nonempty")
	}
	// Move the literal prefix into the search root before compiling wildcard segments.
	split := strings.LastIndex(pattern, "/")
	if wildcard := strings.IndexAny(pattern, "*?["); wildcard >= 0 {
		split = strings.LastIndex(pattern[:wildcard], "/")
	}
	if split >= 0 {
		prefix := pattern[:split]
		if prefix == "" {
			prefix = "/"
		}
		scope = searchPath(scope, filepath.FromSlash(prefix))
		pattern = pattern[split+1:]
	}
	matcher, err := compileSearchGlob(pattern)
	if err != nil {
		return nil, err
	}
	limit, err := searchResultLimit(args.Limit, g.MaxResults, 1000)
	if err != nil {
		return nil, err
	}
	host, err := c.Files.Resolve(scope)
	if resource.IsURI(scope) {
		host = scope
		err = nil
	}
	if err != nil {
		return nil, err
	}
	hostResults, err := searchResultLimit(nil, g.MaxResults, 1000)
	if err != nil {
		return nil, err
	}
	maxOutput := searchOutputLimit(g.MaxOutputBytes)
	key, err := pageQueryKey("glob", struct {
		Scope, Host, WorkingDir         string
		Pattern                         []string
		Limit, HostResults, OutputBytes int
	}{scope, host, c.Files.WorkingDir() + paginationVersion(c), matcher.segments, limit, hostResults, maxOutput})
	if err != nil {
		return nil, err
	}
	var after *searchPosition
	if args.Cursor != "" {
		after = new(searchPosition)
		if err := decodePageCursor(args.Cursor, "glob", key, after); err != nil {
			return nil, err
		}
		if err := after.validate(false); err != nil {
			return nil, err
		}
	}
	out := GlobOutput{Paths: []string{}}
	budget, err := newSearchBudget(maxOutput, out)
	if err != nil {
		return nil, err
	}
	var positions []searchPosition
	hasMore := false
	err = walkResourceOrHost(c, host, after, false, func(_ string, relative string) error {
		if !matcher.matches(filepath.ToSlash(relative)) {
			return nil
		}
		name := filepath.ToSlash(searchPath(scope, relative))
		if len(out.Paths) == limit || !budget.add(name) {
			hasMore = true
			out.Truncated = true
			return errSearchComplete
		}
		out.Paths = append(out.Paths, name)
		positions = append(positions, searchPosition{Path: filepath.ToSlash(relative)})
		return nil
	})
	if errors.Is(err, errSearchComplete) {
		err = nil
	}
	if err != nil {
		out.Truncated = true
	}
	if hasMore && err == nil {
		envelope := out
		envelope.Paths = []string{}
		metadata, encodeErr := json.Marshal(envelope)
		if encodeErr != nil {
			return nil, encodeErr
		}
		encodedSize := len(metadata) + budget.used
		for len(positions) > 0 {
			if err := positions[len(positions)-1].validate(false); err != nil {
				return nil, err
			}
			cursor, encodeErr := encodePageCursor("glob", key, positions[len(positions)-1])
			if encodeErr != nil {
				return nil, encodeErr
			}
			// The quoted base64 cursor replaces the four-byte JSON null.
			if encodedSize+len(cursor)-2 <= maxOutput {
				out.NextCursor = &cursor
				return &out, nil
			}
			encoded, encodeErr := json.Marshal(out.Paths[len(out.Paths)-1])
			if encodeErr != nil {
				return nil, encodeErr
			}
			encodedSize -= len(encoded)
			if len(positions) > 1 {
				encodedSize--
			}
			positions = positions[:len(positions)-1]
			out.Paths = out.Paths[:len(out.Paths)-1]
		}
		out.NextCursor = nil
		return &out, fmt.Errorf("matching path and continuation exceed output limit; narrow the query or increase the host output limit")
	}
	return &out, err
}

type searchGlob struct{ segments []string }

func compileSearchGlob(pattern string) (searchGlob, error) {
	for strings.HasPrefix(pattern, "./") {
		pattern = strings.TrimPrefix(pattern, "./")
	}
	if pattern == "" || strings.HasPrefix(pattern, "/") {
		return searchGlob{}, fmt.Errorf("glob pattern must be nonempty and relative")
	}
	segments := strings.Split(pattern, "/")
	for _, segment := range segments {
		if segment == ".." || segment == "" {
			return searchGlob{}, fmt.Errorf("glob pattern has an invalid path segment")
		}
		if _, err := path.Match(segment, ""); err != nil {
			return searchGlob{}, fmt.Errorf("invalid glob pattern: %w", err)
		}
	}
	return searchGlob{segments: segments}, nil
}

func (g searchGlob) matches(name string) bool {
	parts := strings.Split(name, "/")
	previous := make([]bool, len(parts)+1)
	previous[0] = true
	for _, segment := range g.segments {
		next := make([]bool, len(parts)+1)
		if segment == "**" {
			next[0] = previous[0]
			for i := 1; i <= len(parts); i++ {
				next[i] = previous[i] || next[i-1]
			}
		} else {
			for i, part := range parts {
				matched, _ := path.Match(segment, part)
				next[i+1] = previous[i] && matched
			}
		}
		previous = next
	}
	return previous[len(parts)]
}
