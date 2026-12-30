package files_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func TestEditFile(t *testing.T) {
	patch := func(body string) map[string]any {
		return map[string]any{"path": "file", "patch": "*** Begin Patch\n*** Update File: file\n" + body + "\n*** End Patch"}
	}
	for _, tc := range []struct {
		name, before, after, errorText string
		input                          map[string]any
		count                          int
	}{
		{"exact", "one two three\n", "one TWO three\n", "", map[string]any{"old_string": "two", "new_string": "TWO"}, 1},
		{"overlapping ambiguity", "ababa", "ababa", "ambiguous", map[string]any{"old_string": "aba", "new_string": "x"}, 0},
		{"overlapping replace all", "ababa", "xba", "", map[string]any{"old_string": "aba", "new_string": "x", "replace_all": true}, 1},
		{"multiple trailing newlines", "a", "b", "", map[string]any{"old_string": "a", "new_string": "b\n\n"}, 1},
		{"replace all", "x x\n", "y y\n", "", map[string]any{"old_string": "x", "new_string": "y", "replace_all": true}, 2},
		{"ambiguous", "x x\n", "x x\n", "ambiguous", map[string]any{"old_string": "x", "new_string": "y"}, 0},
		{"exact before normalized", "‘hello’\n'hello'\n", "‘hello’\nchanged\n", "", map[string]any{"old_string": "'hello'", "new_string": "changed"}, 1},
		{"typography", "say “hello”—now\n", "say bye\n", "", map[string]any{"old_string": "\"hello\"-now", "new_string": "bye"}, 1},
		{"trailing whitespace", "\told   \nkeep\n", "\tnew\nkeep\n", "", map[string]any{"old_string": "\told\n", "new_string": "\tnew\n"}, 1},
		{"normalized ambiguity", "“hello”\n“hello”\n", "“hello”\n“hello”\n", "ambiguous", map[string]any{"old_string": "\"hello\"\n", "new_string": "bye\n"}, 0},
		{"literal newline precedence", "x\r\nx\n", "x\r\ny\n", "", map[string]any{"old_string": "x\n", "new_string": "y\n"}, 1},
		{"BOM and mixed endings", "\ufefffirst\r\nold\r\nlast\n", "\ufefffirst\r\nnew\r\nlast\n", "", map[string]any{"old_string": "old\n", "new_string": "new\n"}, 1},
		{"no final newline", "old", "new", "", map[string]any{"old_string": "old", "new_string": "new\n"}, 1},
		{"delete text", "old\nkeep\n", "keep\n", "", map[string]any{"old_string": "old\n", "new_string": ""}, 1},
		{"missing", "old\n", "old\n", "not found", map[string]any{"old_string": "absent", "new_string": "new"}, 0},
		{"empty search", "old\n", "old\n", "empty", map[string]any{"old_string": "", "new_string": "new"}, 0},
		{"no change", "old\n", "old\n", "no changes", map[string]any{"old_string": "old", "new_string": "old"}, 0},
		{"missing replacement", "old\n", "old\n", "new_string", map[string]any{"old_string": "old"}, 0},
		{"patch", "a\nb\nc\nd\n", "a\nB\nc\nD\n", "", patch("@@\n a\n-b\n+B\n@@\n c\n-d\n+D"), 2},
		{"patch anchor", "func1\nx\nfunc2\nx\n", "func1\nx\nfunc2\ny\n", "", patch("@@ func2\n-x\n+y"), 1},
		{"patch context bytes", "a  \r\n\tb\r\nc\n", "a  \r\n\tB\r\nc\n", "", patch("@@\n a\n-b\n+\tB"), 1},
		{"patch tier precedence", "  old   \n old\n", "  NEW\n old\n", "", patch("@@\n-  old\n+  NEW"), 1},
		{"patch earlier ambiguity", " old  \n old   \nold\n", " old  \n old   \nold\n", "ambiguous", patch("@@\n- old\n+ NEW"), 0},
		{"patch length changing hunks", "a\nb\nc\nd\n", "A\nextra\nb\nc\nD\n", "", patch("@@\n-a\n+A\n+extra\n@@\n c\n-d\n+D"), 2},
		{"patch first line BOM", "\ufeffold\r\nlast\n", "\ufeffnew\r\nlast\n", "", patch("@@\n-old\n+new"), 1},
		{"patch EOF", "a\na\n", "a\nb\n", "", patch("@@\n-a\n+b\n*** End of File"), 1},
		{"patch delete all then insert", "a\n", "b\n", "", patch("@@\n-a\n@@\n+b\n*** End of File"), 2},
		{"patch delete all then insert no newline", "a", "b", "", patch("@@\n-a\n@@\n+b\n*** End of File"), 2},
		{"patch delete all then insert BOM", "\ufeffa\n", "\ufeffb\n", "", patch("@@\n-a\n@@\n+b\n*** End of File"), 2},
		{"patch insertion", "a", "a\nb", "", patch("@@\n+b\n*** End of File"), 1},
		{"patch ambiguity", "a\na\n", "a\na\n", "ambiguous", patch("@@\n-a\n+b"), 0},
		{"late failed hunk", "a\nb\n", "a\nb\n", "hunk 2", patch("@@\n-a\n+A\n@@\n-missing\n+new"), 0},
		{"unsupported operation", "a\n", "a\n", "unsupported", map[string]any{"patch": "*** Begin Patch\n*** Delete File: file\n*** End Patch"}, 0},
		{"second file", "a\n", "a\n", "unsupported", patch("@@\n-a\n+b\n*** Update File: other\n@@\n-x\n+y"), 0},
		{"mismatched path", "a\n", "a\n", "path", map[string]any{"patch": "*** Begin Patch\n*** Update File: other\n@@\n-a\n+b\n*** End Patch"}, 0},
		{"mixed branches", "a\n", "a\n", "either", map[string]any{"old_string": "a", "new_string": "b", "patch": "x"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "file")
			if err := os.WriteFile(file, []byte(tc.before), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, 0750); err != nil {
				t.Fatal(err)
			}
			if _, ok := tc.input["path"]; !ok {
				tc.input["path"] = "file"
			}
			ctx := tooltest.Context(t, dir)
			registry, err := tool.NewRegistry([]tool.Tool{filetools.EditFile{}})
			if err != nil {
				t.Fatal(err)
			}
			data, err := registry.Invoke(ctx, model.NewToolCall(model.ToolCallInput{Name: "edit", Arguments: args(tc.input)}))
			if tc.errorText != "" {
				if err == nil || !strings.Contains(strings.ToLower(err.Error()), tc.errorText) {
					t.Fatalf("data=%v err=%v, want %v", data, err, tc.errorText)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				var result struct {
					Path  string `json:"path"`
					Edits int    `json:"edits_applied"`
					Bytes int    `json:"bytes_written"`
				}
				if err := json.Unmarshal(data.Data, &result); err != nil {
					t.Fatal(err)
				}
				if result.Path != "file" || result.Edits != tc.count || result.Bytes != len(tc.after) {
					t.Fatalf("result: %+v", result)
				}
			}
			got, err := os.ReadFile(file)
			if err != nil || string(got) != tc.after {
				t.Fatalf("file=%q err=%v, want %q", got, err, tc.after)
			}
			info, err := os.Stat(file)
			if err != nil || info.Mode().Perm() != 0750 {
				t.Fatalf("permissions changed: %v %v", info, err)
			}
		})
	}
}

func TestEditGrowthBounds(t *testing.T) {
	for _, tc := range []struct {
		name, before, replacement, after string
		limit                            int64
		all, fail                        bool
	}{
		{"trimmed final result", "a", "b\n\n\n", "b", 1, false, false},
		{"large configured bound", "a", "b", "b", math.MaxInt64 - 1, false, false},
		{"replacement expansion", "aaa", "many bytes", "aaa", 3, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "file")
			if err := os.WriteFile(path, []byte(tc.before), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := (filetools.EditFile{MaxBytes: tc.limit}).Execute(tooltest.Context(t, dir), args(map[string]any{"path": "file", "old_string": "a", "new_string": tc.replacement, "replace_all": tc.all}))
			if (err != nil) != tc.fail {
				t.Fatalf("error=%v, expected failure=%v", err, tc.fail)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != tc.after {
				t.Fatalf("file=%q err=%v, want %q", got, err, tc.after)
			}
		})
	}
}

func TestEditPatchValidation(t *testing.T) {
	for _, body := range []string{
		"*** Add File: file\n+x",
		"*** Update File: file\n*** Move to: other\n@@\n-x\n+y",
		"*** Update File: file\n@@\n x",
		"*** Update File: file\n@@\n+y",
		"*** Update File: file\n@@ -1 +1 @@\n-x\n+y",
		"*** Update File: file\n@@\n-x\n+y\n*** End of File\n+z",
		"*** Update File: file\n@@\ninvalid body",
		"*** Update File: file\n@@",
	} {
		t.Run(body, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "file")
			if err := os.WriteFile(path, []byte("x\n"), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := (filetools.EditFile{}).Execute(tooltest.Context(t, dir), args(map[string]any{"path": "file", "patch": "*** Begin Patch\n" + body + "\n*** End Patch"}))
			if err == nil {
				t.Fatal("unsupported patch accepted")
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != "x\n" {
				t.Fatalf("validation changed file: %q %v", got, err)
			}
		})
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if err := os.WriteFile(path, []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := (filetools.EditFile{MaxBytes: 1}).Execute(tooltest.Context(t, dir), args(map[string]any{"path": "file", "patch": "*** Begin Patch\n*** Update File: file\n@@\n-a\n+b\n+\n+\n*** End Patch"}))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "b" {
		t.Fatalf("final-size bound: %q %v", got, err)
	}
}

type editModelID string

func (m editModelID) ModelID() string { return string(m) }
func (editModelID) Generate(context.Context, model.Request) (model.Response, error) {
	panic("unexpected generation")
}

func TestEditModelGuidance(t *testing.T) {
	r, err := tool.NewRegistry([]tool.Tool{filetools.EditFile{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ id, preferred string }{{"gpt-5", "Prefer patch"}, {"GPT-6-codex", "Prefer patch"}, {"gpt-4.1", "Prefer old_string"}, {"gpt-oss-120b", "Prefer old_string"}, {"claude-sonnet", "Prefer old_string"}, {"gemini", "Prefer old_string"}, {"custom", "Prefer old_string"}} {
		defs, err := r.ResolveDefinitions(tool.DescriptionContext{Context: t.Context(), Agent: &agentctx.Agent{Parameters: agentctx.AgentParameters{Model: editModelID(tc.id)}}})
		if err != nil || !strings.Contains(defs[0].Description(), tc.preferred) {
			t.Fatalf("%s guidance: %+v %v", tc.id, defs, err)
		}
	}
}

func TestEditFileBoundsAndOutsideSymlink(t *testing.T) {
	for _, tc := range []struct {
		name, content, path string
		limit               int64
	}{
		{"invalid UTF-8", "a\xff", "file", 0},
		{"read bound", "a long", "file", 3},
		{"result bound", "a", "file", 1},
		{"invalid bound", "a", "file", -1},
		{"directory", "a", ".", 0},
		{"missing file", "a", "missing", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "workspace")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			canary := filepath.Join(parent, "outside")
			if err := os.WriteFile(canary, []byte("a"), 0600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "file")
			if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := (filetools.EditFile{MaxBytes: tc.limit}).Execute(tooltest.Context(t, dir), args(map[string]any{"path": tc.path, "old_string": "a", "new_string": "longer"}))
			if err == nil {
				t.Fatal("invalid edit accepted")
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != tc.content {
				t.Fatalf("failed edit changed file: %q %v", got, err)
			}
			if got, err := os.ReadFile(canary); err != nil || string(got) != "a" {
				t.Fatalf("outside changed: %q %v", got, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
				t.Fatalf("missing file created: %v", err)
			}
		})
	}
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	c := tooltest.Context(t, dir)
	input := args(map[string]any{"path": "link", "old_string": "a", "new_string": "b"})
	if _, err := (filetools.EditFile{}).Execute(c, input); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "b" {
		t.Fatalf("outside changed: %q %v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.Context = ctx
	if _, err := (filetools.EditFile{}).Execute(c, input); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}
