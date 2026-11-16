package workspace_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/sdk/workspace"
)

func openWorkspace(t *testing.T, dir string) *workspace.FS {
	t.Helper()
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := files.Close(); err != nil {
			t.Error(err)
		}
	})
	return files
}

func TestWorkspaceFileOperations(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	files := openWorkspace(t, dir)
	if files.WorkingDir() != dir {
		t.Fatalf("working directory = %q, want %q", files.WorkingDir(), dir)
	}
	for _, value := range []string{"hello 🌎", ""} {
		n, err := files.WriteText(t.Context(), "sub/file", value)
		if err != nil || n != len(value) {
			t.Fatalf("write = %d, %v; want %d bytes", n, err, len(value))
		}
		got, err := files.ReadText(t.Context(), "sub/file", 0)
		if err != nil || got != value {
			t.Fatalf("read = %q, %v; want %q", got, err, value)
		}
	}
	for _, name := range []string{"z", "a"} {
		if _, err := files.WriteText(t.Context(), name, name); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := files.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !reflect.DeepEqual(names, []string{"a", "sub", "z"}) {
		t.Fatalf("directory entries = %v", names)
	}
	if _, err := files.WriteText(t.Context(), "missing/file", "content"); !os.IsNotExist(err) {
		t.Fatalf("missing parent: %v", err)
	}
	if _, err := files.OpenRead("sub"); err == nil {
		t.Fatal("directory accepted as a regular file")
	}
	if _, err := files.WriteText(t.Context(), "sub", "content"); err == nil {
		t.Fatal("directory accepted for writing")
	}
}

func TestWorkspaceOutsidePaths(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "work")
	outside := filepath.Join(parent, "outside")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("initial"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(parent, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	files := openWorkspace(t, dir)
	for _, name := range []string{outside, "../outside", "link/outside"} {
		if _, err := files.WriteText(t.Context(), name, "written"); err != nil {
			t.Fatal(err)
		}
		if _, err := files.UpdateText(t.Context(), name, 0, func(s string) (string, error) { return s + "!", nil }); err != nil {
			t.Fatal(err)
		}
		if got, err := files.ReadText(t.Context(), name, 0); err != nil || got != "written!" {
			t.Fatalf("%q: %q %v", name, got, err)
		}
		if got, err := os.ReadFile(outside); err != nil || string(got) != "written!" {
			t.Fatalf("disk: %q %v", got, err)
		}
	}
	if _, err := files.OpenRead(""); err == nil {
		t.Fatal("empty path accepted")
	}
	// link/.. resolves against the symlink target rather than the lexical parent.
	if err := os.Mkdir(filepath.Join(parent, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(parent, "nested"), filepath.Join(dir, "nested")); err != nil {
		t.Fatal(err)
	}
	if got, err := files.ReadText(t.Context(), "nested/../outside", 0); err != nil || got != "written!" {
		t.Fatalf("symlink parent: %q %v", got, err)
	}
}

func TestWorkspaceDefaultDirectory(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	files := openWorkspace(t, "")
	if files.WorkingDir() != cwd {
		t.Fatalf("cwd: %q", files.WorkingDir())
	}
}

func TestWorkspaceReadBoundsAndEncoding(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		limit         int64
		invalid       bool
	}{
		{name: "empty", limit: 1},
		{name: "exact UTF8 bytes", content: "é", limit: 2},
		{name: "one byte too small", content: "é", limit: 1, invalid: true},
		{name: "invalid UTF8", content: "\xff", invalid: true},
		{name: "default exact limit", content: strings.Repeat("x", 1<<20)},
		{name: "default exceeded", content: strings.Repeat("x", 1<<20+1), invalid: true},
		{name: "negative limit", content: "x", limit: -1, invalid: true},
		{name: "overflowing limit", content: "x", limit: 1<<63 - 1, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "input"), []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := openWorkspace(t, dir).ReadText(t.Context(), "input", tc.limit)
			if tc.invalid {
				if err == nil || got != "" {
					t.Fatalf("invalid read = %q, %v", got, err)
				}
			} else if err != nil || got != tc.content {
				t.Fatalf("read = %q, %v; want %q", got, err, tc.content)
			}
		})
	}
}

func TestWorkspaceCancellationAndReadOnlyOpen(t *testing.T) {
	dir := t.TempDir()
	files := openWorkspace(t, dir)
	if _, err := files.WriteText(t.Context(), "file", "original"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := files.ReadText(ctx, "file", 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
	if _, err := files.WriteText(ctx, "file", "changed"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled write: %v", err)
	}
	if _, err := files.WriteText(t.Context(), "file", "\xff"); err == nil {
		t.Fatal("invalid UTF8 write accepted")
	}
	f, err := files.OpenRead("file")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("changed"); err == nil {
		t.Fatal("read-only handle accepted write")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "file")); err != nil || string(data) != "original" {
		t.Fatalf("failed write changed file: %q, %v", data, err)
	}
}

func TestWorkspaceCloseAndOpenFileOwnership(t *testing.T) {
	dir := t.TempDir()
	files := openWorkspace(t, dir)
	if _, err := files.WriteText(t.Context(), "file", "retained"); err != nil {
		t.Fatal(err)
	}
	f, err := files.OpenRead("file")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := files.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if _, err := files.OpenRead("file"); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("read after close: %v", err)
	}
	if _, err := files.ReadDir("."); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("directory read after close: %v", err)
	}
	if _, err := files.WriteText(t.Context(), "new", "content"); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("write after close: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "new")); !os.IsNotExist(err) {
		t.Fatalf("closed workspace created file: %v", err)
	}
	if got, err := io.ReadAll(f); err != nil || string(got) != "retained" {
		t.Fatalf("caller-owned handle after root close: %q, %v", got, err)
	}
}

func TestWorkspaceOpenRequiresDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{path, filepath.Join(dir, "missing")} {
		if files, err := workspace.Open(path); err == nil {
			files.Close()
			t.Fatalf("non-directory root accepted: %s", path)
		}
	}
}

func TestWorkspaceWorkingDirectoryPreservesSymlinkParent(t *testing.T) {
	parent := t.TempDir()
	for _, dir := range []string{"base", "target", "target/nested"} {
		if err := os.Mkdir(filepath.Join(parent, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(parent, "target/nested"), filepath.Join(parent, "base/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "target/file"), []byte("target"), 0600); err != nil {
		t.Fatal(err)
	}
	files := openWorkspace(t, filepath.Join(parent, "base")+"/link/..")
	if got, err := files.ReadText(t.Context(), "file", 0); err != nil || got != "target" {
		t.Fatalf("cwd resolution: %q %v", got, err)
	}
	var zero workspace.FS
	if _, err := zero.OpenRead("file"); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("zero filesystem: %v", err)
	}
}
