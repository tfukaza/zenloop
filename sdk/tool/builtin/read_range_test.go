package builtin_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool/builtin"
)

func TestReadNumberedRanges(t *testing.T) {
	for _, tc := range []struct {
		name, content, want string
		input               map[string]any
		first, last, next   int
		truncated           bool
		budget              int64
	}{
		{"whole small file", "one\ntwo\n", "1: one\n2: two\n", nil, 1, 2, 0, false, 0},
		{"inclusive range", "one\ntwo\nthree\nfour\n", "2: two\n3: three\n", map[string]any{"start_line": 2, "end_line": 3}, 2, 3, 4, false, 0},
		{"line endings and blanks", "a\r\n\r\né", "1: a\n2: \n3: é\n", nil, 1, 3, 0, false, 0},
		{"empty file", "", "", nil, 0, 0, 0, false, 0},
		{"beyond EOF", "one\n", "", map[string]any{"start_line": 9}, 0, 0, 0, false, 0},
		{"byte page", "a\nb\n", "1: a\n", nil, 1, 1, 2, true, 5},
		{"explicit range byte page", "a\nb\nc\n", "1: a\n", map[string]any{"end_line": 3}, 1, 1, 2, true, 5},
		{"large skipped line", strings.Repeat("x", 1<<20) + "\ntarget\n", "2: target\n", map[string]any{"start_line": 2, "end_line": 2}, 2, 2, 0, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "file"), []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			input := tc.input
			if input == nil {
				input = map[string]any{}
			}
			input["path"] = "file"
			data, err := (builtin.ReadFile{MaxBytes: tc.budget}).Execute(toolContext(t, dir), args(input))
			if err != nil {
				t.Fatal(err)
			}
			var out struct {
				Path, Text string
				First      int  `json:"start_line"`
				Last       int  `json:"end_line"`
				Next       *int `json:"next_line"`
				Truncated  bool
			}
			if err := json.Unmarshal(data.Data, &out); err != nil {
				t.Fatal(err)
			}
			if out.Path != "file" || out.Text != tc.want || out.First != tc.first || out.Last != tc.last || out.Truncated != tc.truncated {
				t.Fatalf("result=%v", data)
			}
			if tc.next == 0 && out.Next != nil || tc.next != 0 && (out.Next == nil || *out.Next != tc.next) {
				t.Fatalf("next_line=%v", data)
			}
		})
	}
}

func TestReadDefaultPageAndValidation(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte(strings.Repeat("x\n", 2001)), 0600); err != nil {
		t.Fatal(err)
	}
	c := toolContext(t, dir)
	data, err := (builtin.ReadFile{}).Execute(c, args(map[string]any{"path": "file"}))
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Text      string
		Next      *int `json:"next_line"`
		Truncated bool
	}
	if err := json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.Text, "\n") != 2000 || !strings.HasSuffix(out.Text, "2000: x\n") || !out.Truncated || out.Next == nil || *out.Next != 2001 {
		t.Fatalf("default page: next=%v truncated=%v lines=%d", out.Next, out.Truncated, strings.Count(out.Text, "\n"))
	}
	for _, input := range []map[string]any{{"start_line": 0}, {"start_line": -1}, {"start_line": 3, "end_line": 2}, {"end_line": 0}} {
		input["path"] = "file"
		if _, err := (builtin.ReadFile{}).Execute(c, args(input)); err == nil {
			t.Fatalf("invalid range accepted: %v", input)
		}
	}
	if _, err := (builtin.ReadFile{MaxBytes: 4}).Execute(c, args(map[string]any{"path": "file"})); err == nil {
		t.Fatal("oversized first numbered line accepted")
	}
	if err := os.WriteFile(file, []byte(strings.Repeat("x\n", 2002)), 0600); err != nil {
		t.Fatal(err)
	}
	data, err = (builtin.ReadFile{}).Execute(c, args(map[string]any{"path": "file", "start_line": 2}))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.Text, "\n") != 2000 || !strings.HasPrefix(out.Text, "2: x\n") || !strings.HasSuffix(out.Text, "2001: x\n") || out.Next == nil || *out.Next != 2002 || !out.Truncated {
		t.Fatal("page is not relative to start_line")
	}
}
