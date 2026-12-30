package files_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func args(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func TestFileTools(t *testing.T) {
	dir := t.TempDir()
	w := filetools.WriteFile{}
	r := filetools.ReadFile{}
	ctx := tooltest.Context(t, dir)
	if _, err := w.Execute(ctx, args(map[string]string{"path": "hello.txt", "content": "hello 🌎"})); err != nil {
		t.Fatal(err)
	}
	got, err := r.Execute(ctx, args(map[string]string{"path": "hello.txt"}))
	var read filetools.ReadFileOutput
	if decodeErr := json.Unmarshal(got.Data, &read); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if err != nil || read.Text != "1: hello 🌎\n" || read.StartLine != 1 || read.EndLine != 1 {
		t.Fatalf("%v, %v", got, err)
	}
	if _, err := w.Execute(ctx, args(map[string]string{"path": "hello.txt", "content": ""})); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Execute(ctx, args(map[string]string{"path": "hello.txt"})); err == nil {
		t.Fatal("missing content accepted")
	}
	if _, err := w.Execute(ctx, args(map[string]string{"path": "missing/file", "content": "x"})); err == nil {
		t.Fatal("missing parent accepted")
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Execute(ctx, args(map[string]string{"path": outside, "content": "changed"})); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Execute(ctx, args(map[string]string{"path": outside})); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "changed" {
		t.Fatalf("outside file changed: %q %v", data, err)
	}
	if raw, err := r.Execute(ctx, args(map[string]string{"path": "."})); err != nil {
		t.Fatal(err)
	} else {
		var listing filetools.ReadFileOutput
		if err := json.Unmarshal(raw.Data, &listing); err != nil || listing.Path != "." || listing.Text == "" {
			t.Fatalf("directory listing: %v %v", raw, err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.Execute(tool.Context{Context: canceled, Files: ctx.Files}, args(map[string]string{"path": "canceled", "content": "x"})); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "canceled")); !os.IsNotExist(err) {
		t.Fatal("canceled write changed file")
	}
	if _, err := r.Execute(tool.Context{Context: canceled, Files: ctx.Files}, args(map[string]string{"path": "hello.txt"})); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
}

func TestReadFileBoundsAndEncoding(t *testing.T) {
	for _, tc := range []struct {
		name, content, errorText string
		limit                    int64
	}{
		{name: "empty", content: "", limit: 1},
		{name: "exact UTF-8 byte limit", content: "é", limit: 6},
		{name: "one byte over limit", content: "é", limit: 5, errorText: "limit"},
		{name: "invalid UTF-8", content: "\xff", limit: 32, errorText: "UTF-8"},
		{name: "negative limit", content: "x", limit: -1, errorText: "invalid file-read limit"},
		{name: "overflowing limit", content: "x", limit: 1<<63 - 1, errorText: "invalid file-read limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "input"), []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := (filetools.ReadFile{MaxBytes: tc.limit}).Execute(tooltest.Context(t, dir), json.RawMessage(`{"path":"input"}`))
			if tc.errorText != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errorText) || len(got.Data) != 0 {
					t.Fatalf("read: content=%v error=%v; want %v error and no content", got, err, tc.errorText)
				}
			} else {
				var out filetools.ReadFileOutput
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(got.Data, &out); err != nil {
					t.Fatal(err)
				}
				want := ""
				if tc.content != "" {
					want = "1: " + tc.content + "\n"
				}
				if out.Text != want || out.Path != "input" {
					t.Fatalf("read=%v, want text=%v", got, want)
				}
			}
		})
	}
}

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
			data, err := (filetools.ReadFile{MaxBytes: tc.budget}).Execute(tooltest.Context(t, dir), args(input))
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
	c := tooltest.Context(t, dir)
	data, err := (filetools.ReadFile{}).Execute(c, args(map[string]any{"path": "file"}))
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
		if _, err := (filetools.ReadFile{}).Execute(c, args(input)); err == nil {
			t.Fatalf("invalid range accepted: %v", input)
		}
	}
	if _, err := (filetools.ReadFile{MaxBytes: 4}).Execute(c, args(map[string]any{"path": "file"})); err == nil {
		t.Fatal("oversized first numbered line accepted")
	}
	if err := os.WriteFile(file, []byte(strings.Repeat("x\n", 2002)), 0600); err != nil {
		t.Fatal(err)
	}
	data, err = (filetools.ReadFile{}).Execute(c, args(map[string]any{"path": "file", "start_line": 2}))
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

func BenchmarkNumberedRead(b *testing.B) {
	for _, tc := range []struct {
		name       string
		start, end int
	}{{"page", 1, 2000}, {"skip", 4000, 4001}} {
		b.Run(tc.name, func(b *testing.B) {
			dir := b.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "input"), []byte(strings.Repeat("ordinary source line\n", 5000)), 0600); err != nil {
				b.Fatal(err)
			}
			files, err := workspace.Open(dir)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = files.Close() })
			ctx := tool.Context{Context: b.Context(), Files: files}
			input := args(map[string]any{"path": "input", "start_line": tc.start, "end_line": tc.end})
			data, err := (filetools.ReadFile{}).Execute(ctx, input)
			if err != nil {
				b.Fatal(err)
			}
			var out filetools.ReadFileOutput
			if err = json.Unmarshal(data.Data, &out); err != nil {
				b.Fatal(err)
			}
			var expected strings.Builder
			for line := tc.start; line <= tc.end; line++ {
				fmt.Fprintf(&expected, "%d: ordinary source line\n", line)
			}
			if out.Text != expected.String() || out.StartLine != tc.start || out.EndLine != tc.end || out.Truncated || out.NextLine == nil || *out.NextLine != tc.end+1 {
				b.Fatalf("unexpected range: %+v", out)
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := (filetools.ReadFile{}).Execute(ctx, input); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestViewImageEnabledAndBounded(t *testing.T) {
	dir := t.TempDir()
	var b bytes.Buffer
	png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 3, 2)))
	os.WriteFile(filepath.Join(dir, "capture.dat"), b.Bytes(), 0600)
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	c := tool.Context{Context: context.Background(), Files: files, Agent: &agentctx.Agent{}}
	args := json.RawMessage(`{"path":"capture.dat"}`)
	if _, err = (filetools.ViewImage{}).Execute(c, args); err == nil {
		t.Fatal("disabled image accepted")
	}
	c.Agent.Parameters.Images = true
	result, err := (filetools.ViewImage{}).Execute(c, args)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 1 || result.Content[0].Image.Width() != 3 {
		t.Fatalf("bad image: %v", result)
	}
	if _, err = (filetools.ViewImage{MaxBytes: int64(b.Len() - 1)}).Execute(c, args); err == nil {
		t.Fatal("oversized image accepted")
	}
	read, err := (filetools.ReadFile{}).Run(c, filetools.ReadFileInput{Path: "capture.dat"})
	if err != nil || !strings.Contains(read.Text, "view_image") {
		t.Fatalf("read=%v %v", read, err)
	}
}
