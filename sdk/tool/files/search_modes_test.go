package files_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestSearchModes(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{"a": "hit hit\nnone\nhit\n", "b": "hit\n", "c": "none\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"content", "files", "count"} {
		t.Run(mode, func(t *testing.T) {
			data, err := (filetools.Search{}).Execute(tooltest.Context(t, dir), args(map[string]any{"pattern": "hit", "mode": mode}))
			if err != nil {
				t.Fatal(err)
			}
			var out filetools.SearchOutput
			if err = json.Unmarshal(data.Data, &out); err != nil {
				t.Fatal(err)
			}
			if out.Mode != mode || out.Truncated {
				t.Fatalf("output: %v", data)
			}
			var fields map[string]json.RawMessage
			if err = json.Unmarshal(data.Data, &fields); err != nil {
				t.Fatal(err)
			}
			expected := map[string]string{"content": "matches", "files": "paths", "count": "counts"}[mode]
			for _, key := range []string{"matches", "paths", "counts"} {
				if (fields[key] != nil) != (key == expected) {
					t.Fatalf("wrong mode fields: %v", data)
				}
			}
			switch mode {
			case "content":
				if !reflect.DeepEqual(out.Matches, []filetools.SearchMatch{{Path: "a", Line: 1, Text: "hit hit"}, {Path: "a", Line: 3, Text: "hit"}, {Path: "b", Line: 1, Text: "hit"}}) {
					t.Fatalf("matches: %v", data)
				}
			case "files":
				if !reflect.DeepEqual(out.Paths, []string{"a", "b"}) {
					t.Fatalf("paths: %v", data)
				}
			case "count":
				if !reflect.DeepEqual(out.Counts, []filetools.SearchCount{{Path: "a", Count: 2}, {Path: "b", Count: 1}}) {
					t.Fatalf("counts: %v", data)
				}
			}
			empty, err := (filetools.Search{}).Execute(tooltest.Context(t, dir), args(map[string]any{"pattern": "absent", "mode": mode}))
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(empty.Data, &fields); err != nil {
				t.Fatal(err)
			}
			if string(fields[expected]) != "[]" {
				t.Fatalf("empty array: %v", empty)
			}
		})
	}
}

func TestSearchModesValidateWholeFileBeforeResults(t *testing.T) {
	for _, mode := range []string{"content", "files", "count"} {
		for _, suffix := range []string{"\x00", "\xff", strings.Repeat("x", 65536)} {
			t.Run(mode+suffix[:1], func(t *testing.T) {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "input"), []byte("hit\n"+suffix), 0600); err != nil {
					t.Fatal(err)
				}
				data, err := (filetools.Search{MaxFileBytes: 65536}).Execute(tooltest.Context(t, dir), args(map[string]any{"pattern": "hit", "mode": mode, "limit": 1}))
				if err != nil {
					t.Fatal(err)
				}
				var out filetools.SearchOutput
				if err = json.Unmarshal(data.Data, &out); err != nil {
					t.Fatal(err)
				}
				if len(out.Matches)+len(out.Paths)+len(out.Counts) != 0 || out.SkippedBinary+out.SkippedLarge != 1 {
					t.Fatalf("invalid file leaked matches: %v", data)
				}
			})
		}
	}
}

func TestSearchAndReadHostPaths(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "workspace")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside")
	if err := os.WriteFile(outside, []byte("hit\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{outside, "../outside", "link"} {
		data, err := (filetools.Search{}).Execute(tooltest.Context(t, dir), args(map[string]any{"pattern": "hit", "path": name}))
		if err != nil {
			t.Fatalf("host path %s: %v", name, err)
		}
		var out filetools.SearchOutput
		if err = json.Unmarshal(data.Data, &out); err != nil || len(out.Matches) != 1 || out.Matches[0].Path != filepath.ToSlash(name) {
			t.Fatalf("host path output %v: %v %v", name, data, err)
		}
		read, err := (filetools.ReadFile{}).Execute(tooltest.Context(t, dir), args(map[string]any{"path": name}))
		if err != nil {
			t.Fatalf("read rejected host path %s: %v", name, err)
		}
		var text filetools.ReadFileOutput
		if err := json.Unmarshal(read.Data, &text); err != nil || text.Text != "1: hit\n" {
			t.Fatalf("host read result: %v %v", read, err)
		}
		paths, err := (filetools.Glob{}).Execute(tooltest.Context(t, dir), args(map[string]any{"pattern": name}))
		if err != nil {
			t.Fatalf("glob rejected host path %s: %v", name, err)
		}
		var found filetools.GlobOutput
		if err := json.Unmarshal(paths.Data, &found); err != nil || !reflect.DeepEqual(found.Paths, []string{filepath.ToSlash(name)}) {
			t.Fatalf("host glob result: %v %v", paths, err)
		}
	}
}

func TestSearchLongLineExceedsOutputBudget(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "input"), []byte("hit"+strings.Repeat("<&", 200000)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := (filetools.Search{}).Execute(tooltest.Context(t, dir), args(map[string]any{"pattern": "hit"}))
	if err == nil || !strings.Contains(err.Error(), "increase the host output limit") {
		t.Fatalf("unreturnable line did not give an actionable error: %v %v", data, err)
	}
	var out filetools.SearchOutput
	if err := json.Unmarshal(data.Data, &out); err != nil || !out.Truncated || len(out.Matches) != 0 || out.NextCursor != nil || len(data.Data) > 64<<10 {
		t.Fatalf("long line output: %v %v", data, err)
	}
}

func TestSearchModeLimits(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("hit\nhit\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"content", "files", "count"} {
		data, err := (filetools.Search{MaxResults: 1}).Execute(tooltest.Context(t, dir), args(map[string]any{"pattern": "hit", "mode": mode, "limit": 999}))
		if err != nil {
			t.Fatal(err)
		}
		var out filetools.SearchOutput
		if err = json.Unmarshal(data.Data, &out); err != nil {
			t.Fatal(err)
		}
		if !out.Truncated || len(out.Matches)+len(out.Paths)+len(out.Counts) != 1 {
			t.Fatalf("limit: %v", data)
		}
		if mode == "count" && out.Counts[0].Count != 2 {
			t.Fatalf("count cut off by result limit: %v", data)
		}
	}
	for _, input := range []map[string]any{{"pattern": "hit", "mode": "bad"}, {"pattern": "[", "mode": "files"}, {"pattern": "[", "mode": "count"}} {
		if _, err := (filetools.Search{}).Execute(tooltest.Context(t, dir), args(input)); err == nil {
			t.Fatalf("invalid args accepted: %v", input)
		}
	}
}
