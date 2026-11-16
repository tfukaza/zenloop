package builtin

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
)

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
