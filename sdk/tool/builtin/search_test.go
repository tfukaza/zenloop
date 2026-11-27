package builtin_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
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
	c := toolContext(t, dir)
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
			data, err := (builtin.Glob{}).Execute(c, args(input))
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
	c := toolContext(t, dir)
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
			data, err := (builtin.Search{}).Execute(c, args(tc.input))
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
	c := toolContext(t, dir)
	for _, defined := range []tool.Tool{builtin.Glob{MaxResults: 1}, builtin.Search{MaxResults: 1}} {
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
	if _, err := (builtin.Search{}).Execute(c, args(map[string]any{"pattern": "hit", "path": "escape.go"})); err != nil {
		t.Fatal("host explicit symlink rejected:", err)
	}
	if _, err := (builtin.Search{}).Execute(c, args(map[string]any{"pattern": "hit", "path": "missing", "glob": "*.go"})); err == nil {
		t.Fatal("nonmatching filter hid missing scope")
	}
	for _, defined := range []tool.Tool{builtin.Glob{MaxResults: 3}, builtin.Search{MaxResults: 2}} {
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
	for _, defined := range []tool.Tool{builtin.Glob{}, builtin.Search{}} {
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
	data, err := (builtin.Search{}).Execute(toolContext(t, dir), args(map[string]any{"pattern": "hit"}))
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
	data, err = (builtin.Search{MaxOutputBytes: 700}).Execute(toolContext(t, dir), args(map[string]any{"pattern": "hit", "path": "a.txt"}))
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
	r, err := tool.NewRegistry([]tool.Tool{builtin.Search{}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := r.Invoke(toolContext(t, dir), model.NewToolCall(model.ToolCallInput{Name: "search", Arguments: args(map[string]any{"pattern": "hit"})}))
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
	data, err := (builtin.Glob{MaxOutputBytes: 700}).Execute(toolContext(t, dir), args(map[string]any{"pattern": "*.go"}))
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
		data, err := (builtin.Glob{}).Execute(toolContext(t, dir), args(map[string]any{"pattern": tc.pattern, "path": tc.path}))
		var out builtin.GlobOutput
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
	if _, err := (builtin.Glob{}).Execute(toolContext(t, dir), args(map[string]any{"pattern": "*/../*.go"})); err == nil {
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
	for _, tool := range []tool.Tool{builtin.Glob{}, builtin.Search{}} {
		input := map[string]any{"pattern": "**/*"}
		if tool.Definition().Name == "search" {
			input = map[string]any{"pattern": "hit", "mode": "files"}
		}
		data, err := tool.Execute(toolContext(t, dir), args(input))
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
	c := toolContext(t, t.TempDir())
	if err := c.Files.Close(); err != nil {
		t.Fatal(err)
	}
	for _, defined := range []tool.Tool{builtin.Search{}, builtin.Glob{}} {
		if _, err := defined.Execute(c, args(map[string]any{"pattern": "x"})); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("%s closed filesystem: %v", defined.Definition().Name, err)
		}
	}
}
