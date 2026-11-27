package builtin

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/resource"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const defaultSearchOutputBytes = 64 << 10

var errSearchComplete = errors.New("search complete")

type searchPosition struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

func (p searchPosition) validate(content bool) error {
	if !utf8.ValidString(p.Path) {
		return fmt.Errorf("continuation requires a UTF-8 path; narrow the query or use bash")
	}
	if p.Line < 0 || content && p.Line < 1 || !content && p.Line != 0 {
		return fmt.Errorf("invalid continuation line")
	}
	if p.Path == "" {
		return nil
	}
	for _, part := range strings.Split(p.Path, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("invalid continuation path")
		}
	}
	return nil
}

func searchOutputLimit(limit int) int {
	if limit == 0 {
		return defaultSearchOutputBytes
	}
	return limit
}

// compareSearchPaths compares sorted traversal components rather than whole paths.
func compareSearchPaths(a, b string) int {
	for {
		partA, restA, moreA := strings.Cut(a, "/")
		partB, restB, moreB := strings.Cut(b, "/")
		if order := strings.Compare(partA, partB); order != 0 {
			return order
		}
		if !moreA || !moreB {
			if moreA {
				return 1
			}
			if moreB {
				return -1
			}
			return 0
		}
		a, b = restA, restB
	}
}

// searchPath joins without cleaning symlink/.. components before OS resolution.
func searchPath(base, name string) string {
	if resource.IsURI(name) {
		return name
	}
	if resource.IsURI(base) {
		if name == "." || name == "" {
			return base
		}
		if strings.HasSuffix(base, "://") {
			return base + name
		}
		return strings.TrimRight(base, "/") + "/" + name
	}
	if filepath.IsAbs(name) {
		return name
	}
	if name == "." || name == "" {
		return base
	}
	if base == "." || base == "./" || base == "" {
		return name
	}
	return strings.TrimRight(base, string(filepath.Separator)) + string(filepath.Separator) + name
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
