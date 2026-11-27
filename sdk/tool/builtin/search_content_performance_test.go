package builtin_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestSearchLineBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, content, pattern string
		want                   []builtin.SearchMatch
		binary                 int
	}{
		{"empty", "", "^$", []builtin.SearchMatch{}, 0},
		{"blank", "\n", "^$", []builtin.SearchMatch{{Path: "input", Line: 1, Text: ""}}, 0},
		{"unicode CRLF", "skip\r\n日本語\r\n", "^日本語$", []builtin.SearchMatch{{Path: "input", Line: 2, Text: "日本語"}}, 0},
		{"final line", "skip\nhit", "^hit$", []builtin.SearchMatch{{Path: "input", Line: 2, Text: "hit"}}, 0},
		{"final CR", "hit\r", "hit", []builtin.SearchMatch{{Path: "input", Line: 1, Text: "hit\r"}}, 0},
		{"UTF8 across reader boundary", strings.Repeat("x", 32767) + "日本語\n", "日本語", []builtin.SearchMatch{{Path: "input", Line: 1, Text: strings.Repeat("x", 32767) + "日本語"}}, 0},
		{"binary after match", "hit\n\x00", "hit", []builtin.SearchMatch{}, 1},
		{"invalid UTF8 after match", "hit\n\xff", "hit", []builtin.SearchMatch{}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "input"), []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			data, err := (builtin.Search{}).Execute(toolContext(t, dir), args(map[string]any{"path": "input", "pattern": tc.pattern, "limit": 1}))
			if err != nil {
				t.Fatal(err)
			}
			var out builtin.SearchOutput
			if err := json.Unmarshal(data.Data, &out); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(out.Matches, tc.want) || out.SkippedBinary != tc.binary || out.Truncated {
				t.Fatalf("output: %v", data)
			}
		})
	}
}

func BenchmarkSearchFile(b *testing.B) {
	for _, tc := range []struct{ name, content string }{
		{"no-match", strings.Repeat("ordinary source line without target\n", 8192)},
		{"sparse", strings.Repeat("ordinary source line\n", 8192) + "needle\n"},
		{"CRLF", strings.Repeat("ordinary source line\r\n", 8192) + "needle\r\n"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			dir := b.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "input"), []byte(tc.content), 0600); err != nil {
				b.Fatal(err)
			}
			fs, err := workspace.Open(dir)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = fs.Close() })
			ctx := tool.Context{Context: context.Background(), Files: fs}
			input := args(map[string]any{"path": "input", "pattern": "needle"})
			data, err := (builtin.Search{}).Execute(ctx, input)
			if err != nil {
				b.Fatal(err)
			}
			var out builtin.SearchOutput
			if err := json.Unmarshal(data.Data, &out); err != nil {
				b.Fatal(err)
			}
			want := []builtin.SearchMatch{}
			if tc.name != "no-match" {
				want = append(want, builtin.SearchMatch{Path: "input", Line: 8193, Text: "needle"})
			}
			if !reflect.DeepEqual(out.Matches, want) || out.Truncated {
				b.Fatalf("unexpected result: %v", data)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.content)))
			for b.Loop() {
				if _, err := (builtin.Search{}).Execute(ctx, input); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
