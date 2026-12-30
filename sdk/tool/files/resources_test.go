package files_test

import (
	"encoding/json"
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/tooltest"
)

func namespaceContext(t *testing.T) tool.Context {
	t.Helper()
	c := tooltest.Context(t, t.TempDir())
	c.Resources = resource.New()
	files := fstest.MapFS{"guide.md": &fstest.MapFile{Data: []byte("hit guide\n")}, "a-b.txt": &fstest.MapFile{Data: []byte("hit sibling\n")}, "a/x.txt": &fstest.MapFile{Data: []byte("hit nested\n")}}
	if err := c.Resources.Mount(t.Context(), "docs://", files); err != nil {
		t.Fatal(err)
	}
	if err := c.Resources.Mount(t.Context(), "skills://example", fstest.MapFS{"SKILL.md": &fstest.MapFile{Data: []byte("hit instructions\n")}}); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNamespaceReadRootsAndSingleFileSearch(t *testing.T) {
	c := namespaceContext(t)
	for _, tc := range []struct{ root, entry string }{{"docs://", "docs://guide.md"}, {"skills://", "skills://example"}} {
		got, err := (filetools.ReadFile{}).Run(c, filetools.ReadFileInput{Path: tc.root})
		if err != nil || !strings.Contains(got.Text, tc.entry) {
			t.Fatalf("directory %s: %+v %v", tc.root, got, err)
		}
	}
	got, err := (filetools.Search{}).Run(c, filetools.SearchInput{Path: "docs://guide.md", Pattern: "hit", Mode: "files"})
	if err != nil || !reflect.DeepEqual(got.Paths, []string{"docs://guide.md"}) {
		t.Fatalf("single file search: %+v %v", got, err)
	}
	read, err := (filetools.ReadFile{}).Run(c, filetools.ReadFileInput{Path: "skills://example/SKILL.md"})
	if err != nil || read.Text != "1: hit instructions\n" {
		t.Fatalf("skill read: %+v %v", read, err)
	}
}

func TestNamespaceSearchAndGlobPaginationPreserveDirectoryOrder(t *testing.T) {
	for _, which := range []string{"search", "glob"} {
		t.Run(which, func(t *testing.T) {
			c := namespaceContext(t)
			one := 1
			cursor := ""
			var paths []string
			for page := 0; page < 5; page++ {
				var got []string
				var next *string
				var err error
				if which == "search" {
					out, e := (filetools.Search{}).Run(c, filetools.SearchInput{Path: "docs://", Pattern: "hit", Mode: "files", Limit: &one, Cursor: cursor})
					err = e
					if out != nil {
						got, next = out.Paths, out.NextCursor
					}
				} else {
					out, e := (filetools.Glob{}).Run(c, filetools.GlobInput{Path: "docs://", Pattern: "**/*", Limit: &one, Cursor: cursor})
					err = e
					if out != nil {
						got, next = out.Paths, out.NextCursor
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				paths = append(paths, got...)
				if next == nil {
					break
				}
				if *next == cursor {
					t.Fatal("cursor made no progress")
				}
				cursor = *next
			}
			want := []string{"docs://a/x.txt", "docs://a-b.txt", "docs://guide.md"}
			if !reflect.DeepEqual(paths, want) {
				t.Fatalf("paged directory order: %v want %v", paths, want)
			}
		})
	}
}

type nonseekFS struct {
	source fs.FS
	read   *int
}

func (s nonseekFS) Open(name string) (fs.File, error) {
	f, err := s.source.Open(name)
	if err != nil {
		return nil, err
	}
	return nonseekFile{File: f, read: s.read}, nil
}
func (s nonseekFS) ReadDir(name string) ([]fs.DirEntry, error) { return fs.ReadDir(s.source, name) }

type nonseekFile struct {
	fs.File
	read *int
}

func (f nonseekFile) Read(p []byte) (int, error) {
	n, err := f.File.Read(p)
	*f.read += n
	return n, err
}

func TestNamespaceReadPaginatesNonseekableFilesAndRejectsReloadCursor(t *testing.T) {
	c := tooltest.Context(t, t.TempDir())
	c.Resources = resource.New()
	count := 0
	source := nonseekFS{source: fstest.MapFS{"large.txt": &fstest.MapFile{Data: []byte(strings.Repeat("aa\n", 10000))}}, read: &count}
	if err := c.Resources.Mount(t.Context(), "docs://", source); err != nil {
		t.Fatal(err)
	}
	read := filetools.ReadFile{MaxBytes: 18}
	first, err := read.Run(c, filetools.ReadFileInput{Path: "docs://large.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Text != "1: aa\n2: aa\n3: aa\n" || first.NextCursor == nil {
		t.Fatalf("first page: %+v", first)
	}
	second, err := read.Run(c, filetools.ReadFileInput{Path: "docs://large.txt", Cursor: first.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if second.Text != "4: aa\n5: aa\n6: aa\n" {
		t.Fatalf("second page: %+v", second)
	}
	if count >= 30000 {
		t.Fatalf("bounded read consumed entire file: %d bytes", count)
	}
	c.Resources = resource.New()
	if err := c.Resources.Mount(t.Context(), "docs://", source); err != nil {
		t.Fatal(err)
	}
	if _, err := read.Run(c, filetools.ReadFileInput{Path: "docs://large.txt", Cursor: first.NextCursor}); err == nil {
		t.Fatal("cursor survived catalog reload")
	}
}

func TestNamespaceWritesAndTraversalAreRejected(t *testing.T) {
	c := namespaceContext(t)
	for _, candidate := range []tool.Tool{filetools.WriteFile{}, filetools.EditFile{}} {
		input := map[string]string{"path": "docs://guide.md", "content": "changed", "old_string": "hit", "new_string": "changed"}
		if candidate.Definition().Name == "write" {
			delete(input, "old_string")
			delete(input, "new_string")
		} else {
			delete(input, "content")
		}
		raw, _ := json.Marshal(input)
		if _, err := candidate.Execute(c, raw); err == nil {
			t.Fatalf("namespace write accepted: %s", candidate.Definition().Name)
		}
	}
	if _, err := (filetools.ReadFile{}).Run(c, filetools.ReadFileInput{Path: "docs://../outside"}); err == nil {
		t.Fatal("traversal accepted")
	}
}
