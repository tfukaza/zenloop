package files_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func paginationFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		name = filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func readPage(t *testing.T, impl filetools.ReadFile, c tool.Context, input map[string]any) filetools.ReadFileOutput {
	t.Helper()
	data, err := impl.Execute(c, args(input))
	if err != nil {
		t.Fatalf("read page: data=%v err=%v", data, err)
	}
	var out filetools.ReadFileOutput
	if err := json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReadCursorPreservesRawPositionAndExplicitRange(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(strconv.FormatBool(explicit), func(t *testing.T) {
			dir := paginationFixture(t, map[string]string{"file": "a\r\nb\r\nc"})
			c := tooltest.Context(t, dir)
			impl := filetools.ReadFile{MaxBytes: 5}
			input := map[string]any{"path": "file"}
			if explicit {
				input["end_line"] = 2
			}
			first := readPage(t, impl, c, input)
			if first.Text != "1: a\n" || first.StartLine != 1 || first.EndLine != 1 || first.NextLine == nil || *first.NextLine != 2 || first.NextCursor == nil || !first.Truncated {
				t.Fatalf("first page: %+v", first)
			}
			input = map[string]any{"path": "file", "cursor": *first.NextCursor}
			second := readPage(t, impl, tooltest.Context(t, dir), input)
			if second.Text != "2: b\n" || second.StartLine != 2 || second.EndLine != 2 || second.NextLine == nil || *second.NextLine != 3 {
				t.Fatalf("second page lost CRLF byte position: %+v", second)
			}
			if replay := readPage(t, impl, c, input); !reflect.DeepEqual(replay, second) {
				t.Fatalf("cursor did not replay: got %+v; want %+v", replay, second)
			}
			if explicit {
				if second.NextCursor != nil || second.Truncated {
					t.Fatalf("completed explicit range offered continuation: %+v", second)
				}
				return
			}
			if second.NextCursor == nil || !second.Truncated {
				t.Fatalf("missing third page: %+v", second)
			}
			last := readPage(t, impl, c, map[string]any{"path": "file", "cursor": *second.NextCursor})
			if last.Text != "3: c\n" || last.NextLine != nil || last.NextCursor != nil || last.Truncated {
				t.Fatalf("EOF page: %+v", last)
			}
		})
	}
}

func TestReadCursorDefaultPageAndSelectedUTF8(t *testing.T) {
	dir := paginationFixture(t, map[string]string{"many": strings.Repeat("x\n", 2001), "invalid": "one\n\xff\n"})
	c := tooltest.Context(t, dir)
	first := readPage(t, filetools.ReadFile{}, c, map[string]any{"path": "many"})
	if first.StartLine != 1 || first.EndLine != 2000 || strings.Count(first.Text, "\n") != 2000 || first.NextCursor == nil {
		t.Fatalf("default page: %+v", first)
	}
	last := readPage(t, filetools.ReadFile{}, c, map[string]any{"path": "many", "cursor": *first.NextCursor})
	if last.Text != "2001: x\n" || last.StartLine != 2001 || last.EndLine != 2001 || last.NextCursor != nil || last.NextLine != nil || last.Truncated {
		t.Fatalf("default continuation: %+v", last)
	}
	selected := readPage(t, filetools.ReadFile{}, c, map[string]any{"path": "invalid", "end_line": 1})
	if selected.Text != "1: one\n" || selected.NextCursor != nil || selected.NextLine == nil || *selected.NextLine != 2 {
		t.Fatalf("unreturned invalid UTF-8 poisoned explicit range: %+v", selected)
	}
}

func TestReadCursorOverflowResumesAtBeginningOfLine(t *testing.T) {
	line := strings.Repeat("x", 32768)
	dir := paginationFixture(t, map[string]string{"file": "a\n" + line + "\nlast\n"})
	c := tooltest.Context(t, dir)
	impl := filetools.ReadFile{MaxBytes: 32}
	first := readPage(t, impl, c, map[string]any{"path": "file"})
	if first.Text != "1: a\n" || first.NextCursor == nil || first.NextLine == nil || *first.NextLine != 2 {
		t.Fatalf("overflow lost prior valid page: %+v", first)
	}
	if data, err := impl.Execute(c, args(map[string]any{"path": "file", "cursor": *first.NextCursor})); err == nil {
		t.Fatalf("continuation skipped the unreturnable line: %v", data)
	}
}

func TestReadCursorRejectsMismatchedArgumentsAndChangedFiles(t *testing.T) {
	dir := paginationFixture(t, map[string]string{"file": "a\nb\nc"})
	c := tooltest.Context(t, dir)
	impl := filetools.ReadFile{MaxBytes: 5}
	first := readPage(t, impl, c, map[string]any{"path": "file"})
	if first.NextCursor == nil {
		t.Fatal("missing continuation")
	}
	for _, input := range []map[string]any{
		{"path": "file", "cursor": *first.NextCursor, "start_line": 2},
		{"path": "file", "cursor": *first.NextCursor, "end_line": 3},
		{"path": "other", "cursor": *first.NextCursor},
		{"cursor": *first.NextCursor},
		{"path": "file", "cursor": "?"},
	} {
		if _, err := impl.Execute(c, args(input)); err == nil {
			t.Fatalf("mismatched cursor accepted: %v", input)
		}
	}
	if _, err := (filetools.ReadFile{MaxBytes: 6}).Execute(c, args(map[string]any{"path": "file", "cursor": *first.NextCursor})); err == nil {
		t.Fatal("changed read policy accepted")
	}
	if _, err := impl.Execute(tooltest.Context(t, t.TempDir()), args(map[string]any{"path": "file", "cursor": *first.NextCursor})); err == nil {
		t.Fatal("changed working directory accepted")
	}
	for _, change := range []string{"shrink", "replace"} {
		t.Run(change, func(t *testing.T) {
			dir := paginationFixture(t, map[string]string{"file": "a\nb\nc"})
			c := tooltest.Context(t, dir)
			first := readPage(t, impl, c, map[string]any{"path": "file"})
			path := filepath.Join(dir, "file")
			if change == "shrink" {
				if err := os.Truncate(path, 1); err != nil {
					t.Fatal(err)
				}
			} else {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				replacement := filepath.Join(dir, "replacement")
				if err := os.WriteFile(replacement, []byte("d\ne\nf"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(replacement, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(replacement, path); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := impl.Execute(c, args(map[string]any{"path": "file", "cursor": *first.NextCursor})); err == nil {
				t.Fatal("stale read position accepted after file change")
			}
		})
	}
}

func TestSearchCursorPagesPreserveModeAndDFSOrder(t *testing.T) {
	dir := paginationFixture(t, map[string]string{"a/x": "hit hit\r\nnone\nhit", "a.go": "hit\n", "b": "none\n"})
	c := tooltest.Context(t, dir)
	for _, mode := range []string{"content", "files", "count"} {
		t.Run(mode, func(t *testing.T) {
			cursor := ""
			var matches []filetools.SearchMatch
			var paths []string
			var counts []filetools.SearchCount
			for page := 0; ; page++ {
				if page > 4 {
					t.Fatal("pagination did not terminate")
				}
				input := map[string]any{"pattern": "hit", "mode": mode, "limit": 1, "cursor": cursor}
				data, err := (filetools.Search{}).Execute(c, args(input))
				if err != nil {
					t.Fatal(err)
				}
				var out filetools.SearchOutput
				if err := json.Unmarshal(data.Data, &out); err != nil {
					t.Fatal(err)
				}
				if len(out.Matches)+len(out.Paths)+len(out.Counts) != 1 {
					t.Fatalf("unexpected page entries: %v", data)
				}
				matches = append(matches, out.Matches...)
				paths = append(paths, out.Paths...)
				counts = append(counts, out.Counts...)
				if out.NextCursor == nil {
					if out.Truncated {
						t.Fatalf("exact EOF marked truncated: %v", data)
					}
					break
				}
				if !out.Truncated || cursor == *out.NextCursor {
					t.Fatalf("invalid continuation: %v", data)
				}
				cursor = *out.NextCursor
			}
			switch mode {
			case "content":
				want := []filetools.SearchMatch{{Path: "a/x", Line: 1, Text: "hit hit"}, {Path: "a/x", Line: 3, Text: "hit"}, {Path: "a.go", Line: 1, Text: "hit"}}
				if !reflect.DeepEqual(matches, want) {
					t.Fatalf("matches: got %+v; want %+v", matches, want)
				}
			case "files":
				if !reflect.DeepEqual(paths, []string{"a/x", "a.go"}) {
					t.Fatalf("paths: %v", paths)
				}
			case "count":
				want := []filetools.SearchCount{{Path: "a/x", Count: 2}, {Path: "a.go", Count: 1}}
				if !reflect.DeepEqual(counts, want) {
					t.Fatalf("counts: got %+v; want %+v", counts, want)
				}
			}
		})
	}
}

func TestSearchCursorOnlyFollowsValidatedFiles(t *testing.T) {
	for _, suffix := range []string{"\x00", "\xff"} {
		for _, mode := range []string{"content", "files", "count"} {
			t.Run(mode+"/"+strconv.Quote(suffix), func(t *testing.T) {
				dir := paginationFixture(t, map[string]string{"a": "hit\n", "b": "hit\n" + suffix})
				data, err := (filetools.Search{}).Execute(tooltest.Context(t, dir), args(map[string]any{"pattern": "hit", "mode": mode, "limit": 1}))
				if err != nil {
					t.Fatal(err)
				}
				var out filetools.SearchOutput
				if err := json.Unmarshal(data.Data, &out); err != nil {
					t.Fatal(err)
				}
				if out.NextCursor != nil || out.Truncated || out.SkippedBinary != 1 {
					t.Fatalf("invalid lookahead produced continuation: %v", data)
				}
			})
		}
	}
}

func TestSearchCursorBindingDefaultsAndReplay(t *testing.T) {
	dir := paginationFixture(t, map[string]string{"a": "hit\nhit\nhit\n"})
	c := tooltest.Context(t, dir)
	impl := filetools.Search{MaxResults: 1}
	data, err := impl.Execute(c, args(map[string]any{"pattern": "hit"}))
	if err != nil {
		t.Fatal(err)
	}
	var first filetools.SearchOutput
	if err := json.Unmarshal(data.Data, &first); err != nil || first.NextCursor == nil {
		t.Fatalf("first page: %v %v", data, err)
	}
	base := map[string]any{"pattern": "hit", "mode": "content", "path": ".", "limit": 1, "cursor": *first.NextCursor}
	second, err := impl.Execute(tooltest.Context(t, dir), args(base))
	if err != nil {
		t.Fatalf("equivalent explicit defaults or new filesystem rejected: %v", err)
	}
	if replay, err := impl.Execute(c, args(base)); err != nil || string(replay.Data) != string(second.Data) {
		t.Fatalf("cursor did not replay same page: %v %v", replay, err)
	}
	for key, value := range map[string]any{"pattern": "other", "mode": "files", "path": "a", "glob": "*", "literal": true, "ignore_case": true} {
		changed := map[string]any{}
		for k, v := range base {
			changed[k] = v
		}
		changed[key] = value
		if _, err := impl.Execute(c, args(changed)); err == nil {
			t.Fatalf("changed %s accepted", key)
		}
	}
	for _, policy := range []filetools.Search{{MaxResults: 1, MaxOutputBytes: 65537}, {MaxResults: 1, MaxFileBytes: 1048577}} {
		if _, err := policy.Execute(c, args(base)); err == nil {
			t.Fatal("changed search policy accepted")
		}
	}
	ctx, cancel := context.WithCancel(c.Context)
	cancel()
	c.Context = ctx
	if _, err := impl.Execute(c, args(base)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled continuation: %v", err)
	}
}

func TestGlobCursorPages(t *testing.T) {
	dir := paginationFixture(t, map[string]string{"a/x": "", "a.go": "", "b": ""})
	c := tooltest.Context(t, dir)
	input := map[string]any{"pattern": "**/*", "limit": 1}
	var paths []string
	for page := 0; ; page++ {
		if page > 3 {
			t.Fatal("glob pagination did not terminate")
		}
		data, err := (filetools.Glob{}).Execute(c, args(input))
		if err != nil {
			t.Fatal(err)
		}
		var out filetools.GlobOutput
		if err := json.Unmarshal(data.Data, &out); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, out.Paths...)
		if out.NextCursor == nil {
			if out.Truncated {
				t.Fatal("glob exact EOF marked truncated")
			}
			break
		}
		if !out.Truncated || len(out.Paths) != 1 {
			t.Fatalf("glob made no progress: %v", data)
		}
		input["cursor"] = *out.NextCursor
	}
	if !reflect.DeepEqual(paths, []string{"a/x", "a.go", "b"}) {
		t.Fatalf("glob order: %v", paths)
	}
}

func TestSearchCursorBytePagesPreserveEscapedText(t *testing.T) {
	text := strings.Repeat("日\"\\<&", 12)
	dir := paginationFixture(t, map[string]string{"file": strings.Repeat(text+"\n", 5)})
	c := tooltest.Context(t, dir)
	input := map[string]any{"pattern": "日", "limit": 100}
	var got []filetools.SearchMatch
	pages := 0
	for {
		pages++
		if pages > 6 {
			t.Fatal("byte pages failed to advance")
		}
		data, err := (filetools.Search{MaxOutputBytes: 700}).Execute(c, args(input))
		if err != nil {
			t.Fatal(err)
		}
		if len(data.Data) > 700 {
			t.Fatalf("serialized output exceeds byte cap: %d", len(data.Data))
		}
		var out filetools.SearchOutput
		if err := json.Unmarshal(data.Data, &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Matches) == 0 {
			t.Fatalf("empty continuation page: %v", data)
		}
		got = append(got, out.Matches...)
		if out.NextCursor == nil {
			break
		}
		input["cursor"] = *out.NextCursor
	}
	if pages < 2 || len(got) != 5 {
		t.Fatalf("did not exercise byte pagination: %d pages, %+v", pages, got)
	}
	for i, match := range got {
		want := filetools.SearchMatch{Path: "file", Line: i + 1, Text: text}
		if match != want {
			t.Fatalf("escaped match: got %+v; want %+v", match, want)
		}
	}
}

func TestGlobCursorBytePagesPreserveUnicodePaths(t *testing.T) {
	files := map[string]string{}
	var want []string
	for i := range 8 {
		name := strconv.Itoa(i) + strings.Repeat("日<&", 8)
		files[name] = ""
		want = append(want, name)
	}
	dir := paginationFixture(t, files)
	c := tooltest.Context(t, dir)
	input := map[string]any{"pattern": "*", "limit": 100}
	var got []string
	pages := 0
	for {
		pages++
		if pages > 9 {
			t.Fatal("glob byte pages failed to advance")
		}
		data, err := (filetools.Glob{MaxOutputBytes: 700}).Execute(c, args(input))
		if err != nil {
			t.Fatal(err)
		}
		if len(data.Data) > 700 {
			t.Fatalf("serialized glob exceeds byte cap: %d", len(data.Data))
		}
		var out filetools.GlobOutput
		if err := json.Unmarshal(data.Data, &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Paths) == 0 {
			t.Fatalf("empty glob continuation: %v", data)
		}
		got = append(got, out.Paths...)
		if out.NextCursor == nil {
			break
		}
		input["cursor"] = *out.NextCursor
	}
	if pages < 2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("byte pages: %d, got %v; want %v", pages, got, want)
	}
}

func TestCursorFitsUsingLastReturnedPath(t *testing.T) {
	long := "b" + strings.Repeat("x", 239)
	dir := paginationFixture(t, map[string]string{"a": "hit\n", long: "hit\n"})
	c := tooltest.Context(t, dir)
	for _, kind := range []string{"search", "glob"} {
		t.Run(kind, func(t *testing.T) {
			var impl tool.Tool = filetools.Search{MaxOutputBytes: 500}
			pattern := "hit"
			if kind == "glob" {
				impl, pattern = filetools.Glob{MaxOutputBytes: 500}, "*"
			}
			input := map[string]any{"pattern": pattern, "limit": 1}
			for page, want := range []string{"a", long} {
				data, err := impl.Execute(c, args(input))
				if err != nil {
					t.Fatal(err)
				}
				if len(data.Data) > 500 {
					t.Fatalf("cursor exceeds serialized budget: %d", len(data.Data))
				}
				var out struct {
					Matches    []filetools.SearchMatch `json:"matches"`
					Paths      []string                `json:"paths"`
					NextCursor *string                 `json:"next_cursor"`
				}
				if err := json.Unmarshal(data.Data, &out); err != nil {
					t.Fatal(err)
				}
				if kind == "search" {
					if len(out.Matches) != 1 || out.Matches[0].Path != want {
						t.Fatalf("wrong search path: %v", data)
					}
				} else if !reflect.DeepEqual(out.Paths, []string{want}) {
					t.Fatalf("wrong glob path: %v", data)
				}
				if page == 0 {
					if out.NextCursor == nil {
						t.Fatalf("missing cursor before long omitted path: %v", data)
					}
					input["cursor"] = *out.NextCursor
				} else if out.NextCursor != nil {
					t.Fatalf("cursor at EOF: %v", data)
				}
			}
		})
	}
}

func TestCursorResumesAfterLastReturnedPathWhenFilesChange(t *testing.T) {
	for _, kind := range []string{"search", "glob"} {
		t.Run(kind, func(t *testing.T) {
			dir := paginationFixture(t, map[string]string{"a": "hit\n", "z": "hit\n"})
			c := tooltest.Context(t, dir)
			var impl tool.Tool = filetools.Search{}
			pattern := "hit"
			if kind == "glob" {
				impl, pattern = filetools.Glob{}, "*"
			}
			input := map[string]any{"pattern": pattern, "limit": 1}
			data, err := impl.Execute(c, args(input))
			if err != nil {
				t.Fatal(err)
			}
			var first struct {
				NextCursor *string `json:"next_cursor"`
			}
			if err := json.Unmarshal(data.Data, &first); err != nil || first.NextCursor == nil {
				t.Fatalf("first page: %v %v", data, err)
			}
			if err := os.Remove(filepath.Join(dir, "a")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "b"), []byte("hit\n"), 0600); err != nil {
				t.Fatal(err)
			}
			input["cursor"] = *first.NextCursor
			data, err = impl.Execute(c, args(input))
			if err != nil {
				t.Fatal(err)
			}
			var out struct {
				Matches []filetools.SearchMatch `json:"matches"`
				Paths   []string                `json:"paths"`
			}
			if err := json.Unmarshal(data.Data, &out); err != nil {
				t.Fatal(err)
			}
			if kind == "search" {
				if len(out.Matches) != 1 || out.Matches[0].Path != "b" {
					t.Fatalf("continuation skipped inserted path after last result: %v", data)
				}
			} else if !reflect.DeepEqual(out.Paths, []string{"b"}) {
				t.Fatalf("continuation skipped inserted path after last result: %v", data)
			}
		})
	}
}

func TestSearchCursorRevalidatesEntireResumedFile(t *testing.T) {
	dir := paginationFixture(t, map[string]string{"a": "hit\nhit\n", "b": "hit\n"})
	c := tooltest.Context(t, dir)
	input := map[string]any{"pattern": "hit", "limit": 1}
	data, err := (filetools.Search{}).Execute(c, args(input))
	if err != nil {
		t.Fatal(err)
	}
	var first filetools.SearchOutput
	if err := json.Unmarshal(data.Data, &first); err != nil || first.NextCursor == nil {
		t.Fatalf("first page: %v %v", data, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("hit\nhit\n\x00"), 0600); err != nil {
		t.Fatal(err)
	}
	input["cursor"] = *first.NextCursor
	data, err = (filetools.Search{}).Execute(c, args(input))
	if err != nil {
		t.Fatal(err)
	}
	var out filetools.SearchOutput
	if err := json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	want := []filetools.SearchMatch{{Path: "b", Line: 1, Text: "hit"}}
	if !reflect.DeepEqual(out.Matches, want) || out.SkippedBinary != 1 || out.NextCursor != nil {
		t.Fatalf("resumed invalid file leaked matches: %v", data)
	}
}

func TestCursorRejectsNonUTF8FilenameWithoutLooping(t *testing.T) {
	dir := paginationFixture(t, map[string]string{"z": "hit\n"})
	if err := os.WriteFile(filepath.Join(dir, "a\xff"), []byte("hit\n"), 0600); err != nil {
		if errors.Is(err, syscall.EILSEQ) || errors.Is(err, syscall.EINVAL) {
			t.Skip("filesystem rejects non-UTF-8 filenames")
		}
		t.Fatal(err)
	}
	c := tooltest.Context(t, dir)
	for _, kind := range []string{"search", "glob"} {
		t.Run(kind, func(t *testing.T) {
			var impl tool.Tool = filetools.Search{}
			pattern := "hit"
			if kind == "glob" {
				impl, pattern = filetools.Glob{}, "*"
			}
			for _, limit := range []int{1, 100} {
				data, err := impl.Execute(c, args(map[string]any{"pattern": pattern, "limit": limit}))
				if limit == 1 {
					if err == nil || !strings.Contains(err.Error(), "UTF-8") {
						t.Fatalf("unrepresentable cursor did not fail clearly: %v %v", data, err)
					}
				} else if err != nil {
					t.Fatalf("nonpaginated filename behavior changed: %v", err)
				}
				var out struct {
					NextCursor *string `json:"next_cursor"`
				}
				if len(data.Data) > 0 {
					if err := json.Unmarshal(data.Data, &out); err != nil {
						t.Fatal(err)
					}
				}
				if out.NextCursor != nil {
					t.Fatalf("lossy cursor could repeat forever: %v", data)
				}
			}
		})
	}
}
