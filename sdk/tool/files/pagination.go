package files

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/tool"
)

func resourceVersion(c tool.Context) string { return strconv.FormatUint(c.Resources.Version(), 10) }

func paginationVersion(c tool.Context) string {
	return ":" + strconv.FormatUint(c.Files.Revision(), 10) + ":" + resourceVersion(c)
}

const maxPageCursorBytes = 16 << 10

type pageCursor struct {
	Version  int             `json:"v"`
	Kind     string          `json:"kind"`
	Query    string          `json:"query"`
	Position json.RawMessage `json:"position"`
}

func pageQueryKey(kind string, query any) (string, error) {
	data, err := json.Marshal(struct {
		Kind  string
		Query any
	}{kind, query})
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(data)
	return base64.RawURLEncoding.EncodeToString(hash[:]), nil
}

func encodePageCursor(kind, key string, position any) (string, error) {
	data, err := json.Marshal(position)
	if err != nil {
		return "", err
	}
	data, err = json.Marshal(pageCursor{Version: 1, Kind: kind, Query: key, Position: data})
	if err != nil {
		return "", err
	}
	if base64.RawURLEncoding.EncodedLen(len(data)) > maxPageCursorBytes {
		return "", fmt.Errorf("continuation cursor exceeds supported length")
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func decodePageCursor(raw, kind, key string, position any) error {
	if len(raw) > maxPageCursorBytes {
		return fmt.Errorf("invalid continuation cursor")
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return fmt.Errorf("invalid continuation cursor")
	}
	var cursor pageCursor
	if json.Unmarshal(data, &cursor) != nil || cursor.Version != 1 || cursor.Kind != kind || cursor.Query != key || len(cursor.Position) == 0 || string(cursor.Position) == "null" {
		return fmt.Errorf("invalid continuation cursor or query changed")
	}
	if err := json.Unmarshal(cursor.Position, position); err != nil {
		return fmt.Errorf("invalid continuation position")
	}
	return nil
}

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
