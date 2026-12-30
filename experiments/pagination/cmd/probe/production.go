package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/tfukaza/zenloop/experiments/pagination"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func (t *tracker) configureProduction(strategy string) error {
	root := t.query.Path
	if t.query.Kind == "read" {
		root = filepath.Dir(root)
	}
	fs, err := workspace.Open(root)
	if err != nil {
		return err
	}
	t.files = fs
	t.strategy = strategy
	switch t.query.Kind {
	case "search":
		t.production = filetools.Search{MaxResults: t.query.Limit, MaxOutputBytes: t.query.MaxBytes, MaxFileBytes: t.query.MaxFileBytes}
	case "glob":
		t.production = filetools.Glob{MaxResults: t.query.Limit, MaxOutputBytes: t.query.MaxBytes}
	case "read":
		if t.query.Limit != 2000 {
			return fmt.Errorf("production read uses 2000-line default pages")
		}
		t.production = filetools.ReadFile{MaxBytes: int64(t.query.MaxBytes)}
	default:
		return fmt.Errorf("unknown production kind")
	}
	if strategy == "production-lines" && t.query.Kind != "read" {
		return fmt.Errorf("production-lines requires read")
	}
	return nil
}
func (t *tracker) arguments() json.RawMessage {
	args := map[string]any{}
	if t.production == nil {
		args["cursor"] = t.last.NextCursor
	} else {
		switch t.query.Kind {
		case "search":
			args["pattern"] = t.query.Pattern
			args["mode"] = t.query.Mode
			args["limit"] = t.query.Limit
		case "glob":
			args["pattern"] = t.query.Pattern
			args["limit"] = t.query.Limit
		case "read":
			args["path"] = filepath.Base(t.query.Path)
		}
		if t.strategy == "production-lines" {
			if t.nextLine != nil {
				args["start_line"] = *t.nextLine
			}
		} else if t.last.NextCursor != "" {
			args["cursor"] = t.last.NextCursor
		}
	}
	raw, _ := json.Marshal(args)
	return raw
}
func (t *tracker) toolName() string {
	if t.production != nil {
		return t.production.Definition().Name
	}
	return "page"
}
func (t *tracker) expectedRaw() json.RawMessage {
	if t.lastRaw != nil {
		return t.lastRaw
	}
	raw, _ := json.Marshal(t.last)
	return raw
}
func equalJSON(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

func (t *tracker) productionPage(ctx context.Context, args json.RawMessage) (pagination.Page, json.RawMessage, error) {
	raw, err := t.production.Execute(tool.Context{Context: ctx, Files: t.files}, args)
	if err != nil {
		return pagination.Page{}, raw.Data, err
	}
	var out struct {
		Path       string                  `json:"path"`
		Matches    []filetools.SearchMatch `json:"matches"`
		Paths      []string                `json:"paths"`
		Counts     []filetools.SearchCount `json:"counts"`
		NextCursor *string                 `json:"next_cursor"`
		NextLine   *int                    `json:"next_line"`
		StartLine  int                     `json:"start_line"`
		Text       string                  `json:"text"`
	}
	if err = json.Unmarshal(raw.Data, &out); err != nil {
		return pagination.Page{}, raw.Data, err
	}
	page := pagination.Page{Entries: []pagination.Entry{}}
	if out.NextCursor != nil {
		page.NextCursor = *out.NextCursor
	}
	switch t.query.Kind {
	case "search":
		for _, v := range out.Matches {
			page.Entries = append(page.Entries, pagination.Entry{Path: v.Path, Line: v.Line, Text: v.Text})
		}
		for _, v := range out.Paths {
			page.Entries = append(page.Entries, pagination.Entry{Path: v})
		}
		for _, v := range out.Counts {
			page.Entries = append(page.Entries, pagination.Entry{Path: v.Path, Count: v.Count})
		}
	case "glob":
		for _, v := range out.Paths {
			page.Entries = append(page.Entries, pagination.Entry{Path: v})
		}
	case "read":
		if out.Path != filepath.Base(t.query.Path) {
			return page, raw.Data, fmt.Errorf("incorrect read result path")
		}
		t.nextLine = out.NextLine
		if t.strategy == "production-lines" && out.NextLine != nil {
			page.NextCursor = strconv.Itoa(*out.NextLine)
		}
		if out.Text != "" {
			for i, line := range strings.Split(strings.TrimSuffix(out.Text, "\n"), "\n") {
				number := out.StartLine + i
				prefix := strconv.Itoa(number) + ": "
				if !strings.HasPrefix(line, prefix) {
					return page, raw.Data, fmt.Errorf("incorrect numbered read line")
				}
				page.Entries = append(page.Entries, pagination.Entry{Path: t.query.Path, Line: number, Text: strings.TrimPrefix(line, prefix)})
			}
		}
	}
	return page, raw.Data, nil
}
func (t *tracker) close() error {
	if t.production != nil {
		return t.files.Close()
	}
	return t.engine.Close()
}
