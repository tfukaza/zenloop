package files_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func searchFixture(t *testing.T) string {
	t.Helper()
	parent := t.TempDir()
	dir := filepath.Join(parent, "workspace")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(parent, "outside"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "outside", "canary.go"), []byte("hit escaped"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"root.go": "hit root\nsecond hit\n", "names/a.txt": "unrelated", "names/aa.txt": "unrelated", "nested/child.go": "HIT child\n", "nested/deep/file.txt": "literal a.b\nregex axb\n", ".hidden/secret.go": "hit hidden\n", "ignored/file.go": "hit ignored\n", ".gitignore": "ignored/\n", ".git/config": "hit excluded\n", "nested/.git/config": "hit excluded\n"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside.go")
	if err := os.WriteFile(outside, []byte("hit outside\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "nested"), filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("root.go", filepath.Join(dir, "inside.go")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestGlobPatternsAndScope(t *testing.T) {
	dir := searchFixture(t)
	c := tooltest.Context(t, dir)
	for _, tc := range []struct {
		pattern, path string
		want          []string
	}{
		{"*.go", "", []string{"escape.go", "inside.go", "root.go"}},
		{"*.go", "./", []string{"escape.go", "inside.go", "root.go"}},
		{"./*.go", "", []string{"escape.go", "inside.go", "root.go"}},
		{"**/*.go", "", []string{".hidden/secret.go", "alias/child.go", "escape.go", "ignored/file.go", "inside.go", "nested/child.go", "root.go"}},
		{"**/?.go", "", []string{}},
		{"names/?.txt", "", []string{"names/a.txt"}},
		{"names/[ab].txt", "", []string{"names/a.txt"}},
		{"names/[bc].txt", "", []string{}},
		{"**/*.[gt][ox]", "nested", []string{"nested/child.go"}},
		{"**/*.txt", "nested", []string{"nested/deep/file.txt"}},
	} {
		t.Run(tc.pattern+tc.path, func(t *testing.T) {
			input := map[string]any{"pattern": tc.pattern}
			if tc.path != "" {
				input["path"] = tc.path
			}
			data, err := (filetools.Glob{}).Execute(c, args(input))
			if err != nil {
				t.Fatal(err)
			}
			var out struct {
				Paths     []string
				Truncated bool
			}
			if err := json.Unmarshal(data.Data, &out); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(out.Paths, tc.want) || out.Truncated {
				t.Fatalf("result=%v want=%v", data, tc.want)
			}
		})
	}
}

func TestSearchStructuredMatches(t *testing.T) {
	dir := searchFixture(t)
	c := tooltest.Context(t, dir)
	for _, tc := range []struct {
		name  string
		input map[string]any
		paths []string
		lines []int
		text  []string
	}{
		{"all text", map[string]any{"pattern": "hit", "glob": "**/*.go", "path": "./"}, []string{".hidden/secret.go", "escape.go", "ignored/file.go", "inside.go", "inside.go", "root.go", "root.go"}, []int{1, 1, 1, 1, 2, 1, 2}, []string{"hit hidden", "hit outside", "hit ignored", "hit root", "second hit", "hit root", "second hit"}},
		{"case insensitive", map[string]any{"pattern": "hit", "path": "nested", "ignore_case": true, "glob": "*.go"}, []string{"nested/child.go"}, []int{1}, []string{"HIT child"}},
		{"literal", map[string]any{"pattern": "a.b", "literal": true}, []string{"alias/deep/file.txt", "nested/deep/file.txt"}, []int{1, 1}, []string{"literal a.b", "literal a.b"}},
		{"regex decoy", map[string]any{"pattern": "a.b", "path": "nested/deep/file.txt"}, []string{"nested/deep/file.txt", "nested/deep/file.txt"}, []int{1, 2}, []string{"literal a.b", "regex axb"}},
		{"safe explicit symlink", map[string]any{"pattern": "hit", "path": "inside.go"}, []string{"inside.go", "inside.go"}, []int{1, 2}, []string{"hit root", "second hit"}},
		{"single file", map[string]any{"pattern": "^second", "path": "root.go"}, []string{"root.go"}, []int{2}, []string{"second hit"}},
		{"no matches", map[string]any{"pattern": "absent"}, []string{}, []int{}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := (filetools.Search{}).Execute(c, args(tc.input))
			if err != nil {
				t.Fatal(err)
			}
			var out struct {
				Matches []struct {
					Path string
					Line int
					Text string
				}
				Truncated bool
			}
			if err := json.Unmarshal(data.Data, &out); err != nil {
				t.Fatal(err)
			}
			if len(out.Matches) != len(tc.paths) || out.Truncated {
				t.Fatalf("result=%v", data)
			}
			for i, m := range out.Matches {
				if m.Path != tc.paths[i] || m.Line != tc.lines[i] || m.Text != tc.text[i] {
					t.Fatalf("match %d: %+v", i, m)
				}
			}
		})
	}
}

func TestSearchLimitsAndValidation(t *testing.T) {
	dir := searchFixture(t)
	c := tooltest.Context(t, dir)
	for _, defined := range []tool.Tool{filetools.Glob{MaxResults: 1}, filetools.Search{MaxResults: 1}} {
		r, err := tool.NewRegistry([]tool.Tool{defined})
		if err != nil {
			t.Fatal(err)
		}
		input := map[string]any{"pattern": "**/*.go", "limit": 9999}
		if defined.Definition().Name == "search" {
			input["pattern"] = "hit"
		}
		data, err := r.Invoke(c, model.NewToolCall(model.ToolCallInput{Name: defined.Definition().Name, Arguments: args(input)}))
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Paths     []string
			Matches   []json.RawMessage
			Truncated bool
		}
		if err := json.Unmarshal(data.Data, &out); err != nil {
			t.Fatal(err)
		}
		if !out.Truncated || len(out.Paths)+len(out.Matches) != 1 {
			t.Fatalf("limit: %v", data)
		}
	}
	if _, err := (filetools.Search{}).Execute(c, args(map[string]any{"pattern": "hit", "path": "missing", "glob": "*.go"})); err == nil {
		t.Fatal("nonmatching filter hid missing scope")
	}
	for _, defined := range []tool.Tool{filetools.Glob{MaxResults: 3}, filetools.Search{MaxResults: 2}} {
		input := map[string]any{"pattern": "*.go"}
		if defined.Definition().Name == "search" {
			input = map[string]any{"pattern": "hit", "path": "root.go"}
		}
		data, err := defined.Execute(c, args(input))
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Paths   []string
			Matches []struct {
				Path string
				Line int
			}
			Truncated bool
		}
		if err := json.Unmarshal(data.Data, &out); err != nil {
			t.Fatal(err)
		}
		if out.Truncated {
			t.Fatalf("exact limit falsely truncated: %v", data)
		}
		if defined.Definition().Name == "glob" {
			if !reflect.DeepEqual(out.Paths, []string{"escape.go", "inside.go", "root.go"}) {
				t.Fatalf("exact path limit lost a result: %v", data)
			}
		} else if len(out.Matches) != 2 || out.Matches[1].Path != "root.go" || out.Matches[1].Line != 2 {
			t.Fatalf("exact match limit lost a result: %v", data)
		}
	}
	for _, defined := range []tool.Tool{filetools.Glob{}, filetools.Search{}} {
		for _, input := range []map[string]any{{"pattern": "["}, {"pattern": "x", "limit": 0}, {"pattern": "x", "path": "missing"}} {
			if _, err := defined.Execute(c, args(input)); err == nil {
				t.Fatalf("%s accepted %v", defined.Definition().Name, input)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		canceled := c
		canceled.Context = ctx
		if _, err := defined.Execute(canceled, args(map[string]any{"pattern": "x"})); !errors.Is(err, context.Canceled) {
			t.Fatalf("%s cancellation: %v", defined.Definition().Name, err)
		}
	}
}

func TestSearchSkippedFilesAndOutputBudget(t *testing.T) {
	dir := t.TempDir()
	for name, value := range map[string]string{"a.txt": "hit\n", "binary": "hit\nlate\x00\n", "invalid": "hit\nlate\xff\n", "large": "hit" + strings.Repeat("x", 1<<20)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	data, err := (filetools.Search{}).Execute(tooltest.Context(t, dir), args(map[string]any{"pattern": "hit"}))
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Matches       []json.RawMessage
		SkippedBinary int `json:"skipped_binary"`
		SkippedLarge  int `json:"skipped_large"`
		Truncated     bool
	}
	if err := json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Matches) != 1 || out.SkippedBinary != 2 || out.SkippedLarge != 1 || !out.Truncated {
		t.Fatalf("skips: %v", data)
	}
	file := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(file, []byte(strings.Repeat("hit "+strings.Repeat("x", 80)+"\n", 10)), 0600); err != nil {
		t.Fatal(err)
	}
	data, err = (filetools.Search{MaxOutputBytes: 700}).Execute(tooltest.Context(t, dir), args(map[string]any{"pattern": "hit", "path": "a.txt"}))
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(data.Data) || len(data.Data) > 700 {
		t.Fatalf("unbounded output: %d bytes", len(data.Data))
	}
	if err := json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	if !out.Truncated || len(out.Matches) == 0 || len(out.Matches) >= 10 {
		t.Fatalf("byte limit: %v", data)
	}
}

func TestSearchPartialResultOnReadFailure(t *testing.T) {
	dir := t.TempDir()
	good, bad := filepath.Join(dir, "a.txt"), filepath.Join(dir, "z.txt")
	if err := os.WriteFile(good, []byte("hit\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte("hit\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bad, 0600) })
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(bad); err == nil {
		t.Skip("filesystem permits reads despite removed permission")
	}
	r, err := tool.NewRegistry([]tool.Tool{filetools.Search{}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := r.Invoke(tooltest.Context(t, dir), model.NewToolCall(model.ToolCallInput{Name: "search", Arguments: args(map[string]any{"pattern": "hit"})}))
	if err == nil {
		t.Fatal("read failure hidden")
	}
	var out struct {
		Matches []struct {
			Path string
			Line int
			Text string
		}
	}
	if err := json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Matches) != 1 || out.Matches[0].Path != "a.txt" || out.Matches[0].Line != 1 || out.Matches[0].Text != "hit" {
		t.Fatalf("partial data lost: %v", data)
	}
}

func TestGlobOutputBudget(t *testing.T) {
	dir := t.TempDir()
	for i := range 10 {
		name := string(rune('a'+i)) + strings.Repeat("x", 80) + ".go"
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	data, err := (filetools.Glob{MaxOutputBytes: 700}).Execute(tooltest.Context(t, dir), args(map[string]any{"pattern": "*.go"}))
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Paths     []string
		Truncated bool
	}
	if err := json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	if len(data.Data) > 700 || len(out.Paths) == 0 || len(out.Paths) >= 10 || !out.Truncated {
		t.Fatalf("byte budget: %v", data)
	}
}

func TestGlobOutsidePatternsAndSymlinkResolution(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "work")
	outside := filepath.Join(parent, "outside")
	for _, d := range []string{dir, outside, filepath.Join(outside, "nested")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "a.go"), []byte("hit"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "nested"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ pattern, path, want string }{
		{"../outside/*.go", "", "../outside/a.go"},
		{filepath.ToSlash(outside) + "/**/*.go", "missing", filepath.ToSlash(outside) + "/a.go"},
		{"../outside/a.go", "", "../outside/a.go"},
		{"*.go", "link/..", "link/../a.go"},
	} {
		data, err := (filetools.Glob{}).Execute(tooltest.Context(t, dir), args(map[string]any{"pattern": tc.pattern, "path": tc.path}))
		var out filetools.GlobOutput
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data.Data, &out); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(out.Paths, []string{tc.want}) || out.Truncated {
			t.Fatalf("%+v: %v", tc, data)
		}
	}
	if _, err := (filetools.Glob{}).Execute(tooltest.Context(t, dir), args(map[string]any{"pattern": "*/../*.go"})); err == nil {
		t.Fatal("parent segment after wildcard accepted")
	}
}

func TestSearchAndGlobFollowAliasesWithoutCycles(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "real", ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "real", ".git", "a"), []byte("hit"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, filepath.Join(dir, "real", "back")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	want := []string{"alias/.git/a", "real/.git/a"}
	for _, tool := range []tool.Tool{filetools.Glob{}, filetools.Search{}} {
		input := map[string]any{"pattern": "**/*"}
		if tool.Definition().Name == "search" {
			input = map[string]any{"pattern": "hit", "mode": "files"}
		}
		data, err := tool.Execute(tooltest.Context(t, dir), args(input))
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Paths     []string
			Truncated bool
		}
		if err := json.Unmarshal(data.Data, &out); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(out.Paths, want) || out.Truncated {
			t.Fatalf("%v: %v", tool.Definition().Name, data)
		}
	}
}

func TestSearchAndGlobRejectClosedSessionFilesystem(t *testing.T) {
	c := tooltest.Context(t, t.TempDir())
	if err := c.Files.Close(); err != nil {
		t.Fatal(err)
	}
	for _, defined := range []tool.Tool{filetools.Search{}, filetools.Glob{}} {
		if _, err := defined.Execute(c, args(map[string]any{"pattern": "x"})); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("%s closed filesystem: %v", defined.Definition().Name, err)
		}
	}
}

func TestTraversalUsesCallerScopeBeforePaginationAndCounts(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "catalog"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"catalog/a.md", "catalog/b.md", "catalog/c.md", "ordinary.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("needle\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	caller := func(version uint64, grants ...string) tool.Context {
		rules := []workspace.Rule{{Path: "catalog", Tree: true, Container: true}}
		for _, grant := range grants {
			rules = append(rules, workspace.Rule{Path: "catalog/" + grant, Read: true})
		}
		return tool.Context{Context: t.Context(), Files: files.Scoped(workspace.Scope{Revision: version, Rules: rules})}
	}
	ctx := caller(1, "b.md", "c.md")
	glob := filetools.Glob{}
	args := filetools.GlobInput{Path: "catalog", Pattern: "*.md", Limit: new(1)}
	first, err := glob.Run(ctx, args)
	if err != nil || !slices.Equal(first.Paths, []string{"catalog/b.md"}) || first.NextCursor == nil {
		t.Fatalf("first glob = %+v, %v", first, err)
	}
	args.Cursor = *first.NextCursor
	second, err := glob.Run(ctx, args)
	if err != nil || !slices.Equal(second.Paths, []string{"catalog/c.md"}) || second.NextCursor != nil {
		t.Fatalf("second glob = %+v, %v", second, err)
	}
	if _, err := glob.Run(caller(2, "c.md"), args); err == nil {
		t.Fatal("stale glob cursor succeeded")
	}
	counts, err := (filetools.Search{}).Run(ctx, filetools.SearchInput{Path: "catalog", Pattern: "needle", Mode: "count"})
	want := []filetools.SearchCount{{Path: "catalog/b.md", Count: 1}, {Path: "catalog/c.md", Count: 1}}
	if err != nil || !slices.Equal(counts.Counts, want) || counts.SkippedLarge != 0 || counts.SkippedBinary != 0 || counts.Truncated {
		t.Fatalf("search counts = %+v, %v", counts, err)
	}
	for _, path := range []string{"catalog/a.md", "catalog/missing.md"} {
		if _, err := (filetools.ReadFile{}).Run(ctx, filetools.ReadFileInput{Path: path}); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("read %s: %v", path, err)
		}
	}
}

func sparseSearchFixture(t testing.TB, count int) *workspace.FS {
	t.Helper()
	dir := t.TempDir()
	content := "needle\n" + strings.Repeat("x", (1<<20)-7)
	for i := range count {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%03d.txt", i)), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	return files
}

func TestSearchSparseMatchesAcrossLargeFiles(t *testing.T) {
	files := sparseSearchFixture(t, 8)
	data, err := (filetools.Search{}).Execute(tool.Context{Context: t.Context(), Files: files}, json.RawMessage(`{"pattern":"needle"}`))
	if err != nil {
		t.Fatal(err)
	}
	var out filetools.SearchOutput
	if err = json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Matches) != 8 || out.Truncated || out.SkippedBinary != 0 || out.SkippedLarge != 0 {
		t.Fatalf("result: %v", data)
	}
	for i, match := range out.Matches {
		if match.Path != fmt.Sprintf("%03d.txt", i) || match.Line != 1 || match.Text != "needle" {
			t.Fatalf("match %d: %+v", i, match)
		}
	}
}

func BenchmarkSearchSparseMatches(b *testing.B) {
	files := sparseSearchFixture(b, 200)
	ctx := tool.Context{Context: b.Context(), Files: files}
	args := json.RawMessage(`{"pattern":"needle"}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := (filetools.Search{}).Execute(ctx, args); err != nil {
			b.Fatal(err)
		}
	}
}

func TestSearchLineBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, content, pattern string
		want                   []filetools.SearchMatch
		binary                 int
	}{
		{"empty", "", "^$", []filetools.SearchMatch{}, 0},
		{"blank", "\n", "^$", []filetools.SearchMatch{{Path: "input", Line: 1, Text: ""}}, 0},
		{"unicode CRLF", "skip\r\n日本語\r\n", "^日本語$", []filetools.SearchMatch{{Path: "input", Line: 2, Text: "日本語"}}, 0},
		{"final line", "skip\nhit", "^hit$", []filetools.SearchMatch{{Path: "input", Line: 2, Text: "hit"}}, 0},
		{"final CR", "hit\r", "hit", []filetools.SearchMatch{{Path: "input", Line: 1, Text: "hit\r"}}, 0},
		{"UTF8 across reader boundary", strings.Repeat("x", 32767) + "日本語\n", "日本語", []filetools.SearchMatch{{Path: "input", Line: 1, Text: strings.Repeat("x", 32767) + "日本語"}}, 0},
		{"binary after match", "hit\n\x00", "hit", []filetools.SearchMatch{}, 1},
		{"invalid UTF8 after match", "hit\n\xff", "hit", []filetools.SearchMatch{}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "input"), []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			data, err := (filetools.Search{}).Execute(tooltest.Context(t, dir), args(map[string]any{"path": "input", "pattern": tc.pattern, "limit": 1}))
			if err != nil {
				t.Fatal(err)
			}
			var out filetools.SearchOutput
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
			data, err := (filetools.Search{}).Execute(ctx, input)
			if err != nil {
				b.Fatal(err)
			}
			var out filetools.SearchOutput
			if err := json.Unmarshal(data.Data, &out); err != nil {
				b.Fatal(err)
			}
			want := []filetools.SearchMatch{}
			if tc.name != "no-match" {
				want = append(want, filetools.SearchMatch{Path: "input", Line: 8193, Text: "needle"})
			}
			if !reflect.DeepEqual(out.Matches, want) || out.Truncated {
				b.Fatalf("unexpected result: %v", data)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.content)))
			for b.Loop() {
				if _, err := (filetools.Search{}).Execute(ctx, input); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
