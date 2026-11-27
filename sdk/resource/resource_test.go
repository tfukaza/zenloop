package resource_test

import (
	"context"
	"errors"
	"github.com/tfukaza/zenloop/sdk/workspace"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/fstest"

	"github.com/tfukaza/zenloop/sdk/resource"
)

func TestMembershipIsSnapshottedButContentsAreLive(t *testing.T) {
	source := fstest.MapFS{"old.txt": &fstest.MapFile{Data: []byte("old")}}
	catalog := resource.New()
	if err := catalog.Mount(t.Context(), "docs://", source); err != nil {
		t.Fatal(err)
	}
	source["old.txt"].Data = []byte("edited")
	source["new.txt"] = &fstest.MapFile{Data: []byte("new")}
	got, err := catalog.ReadText(t.Context(), "docs://old.txt", 100)
	if err != nil || got != "edited" {
		t.Fatalf("live content = %q, %v", got, err)
	}
	if _, err := catalog.Open("docs://new.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("new membership visible before reload: %v", err)
	}
	paths, err := catalog.Paths("docs://", false)
	if err != nil || !reflect.DeepEqual(paths, []string{"docs://old.txt"}) {
		t.Fatalf("paths = %v, %v", paths, err)
	}
	reloaded := resource.New()
	if err := reloaded.Mount(t.Context(), "docs://", source); err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.Open("docs://new.txt"); err != nil {
		t.Fatal(err)
	}
	if catalog.Version() == reloaded.Version() {
		t.Fatal("reload reused cursor version")
	}
}

func TestMountMergesDirectoriesAndRejectsConflicts(t *testing.T) {
	for _, tc := range []struct {
		name     string
		second   fstest.MapFS
		conflict bool
	}{
		{"merge", fstest.MapFS{"shared/b.md": &fstest.MapFile{Data: []byte("B")}}, false},
		{"same file", fstest.MapFS{"shared/a.md": &fstest.MapFile{Data: []byte("B")}}, true},
		{"file directory", fstest.MapFS{"shared": &fstest.MapFile{Data: []byte("B")}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := resource.New()
			if err := catalog.Mount(t.Context(), "docs://", fstest.MapFS{"shared/a.md": &fstest.MapFile{Data: []byte("A")}}); err != nil {
				t.Fatal(err)
			}
			err := catalog.Mount(t.Context(), "docs://", tc.second)
			if (err != nil) != tc.conflict {
				t.Fatalf("conflict=%v error=%v", tc.conflict, err)
			}
			if !tc.conflict {
				paths, err := catalog.Paths("docs://", false)
				if err != nil || !reflect.DeepEqual(paths, []string{"docs://shared/a.md", "docs://shared/b.md"}) {
					t.Fatalf("merged paths: %v %v", paths, err)
				}
			}
		})
	}
}

func TestReadRejectsInvalidEncodingBoundsAndCancellation(t *testing.T) {
	catalog := resource.New()
	if err := catalog.Mount(t.Context(), "docs://", fstest.MapFS{"valid": &fstest.MapFile{Data: []byte("é")}, "invalid": &fstest.MapFile{Data: []byte{0xff}}}); err != nil {
		t.Fatal(err)
	}
	if got, err := catalog.ReadText(t.Context(), "docs://valid", 2); err != nil || got != "é" {
		t.Fatalf("exact limit: %q %v", got, err)
	}
	for _, tc := range []struct {
		name  string
		limit int64
	}{{"docs://valid", 1}, {"docs://invalid", 10}} {
		if _, err := catalog.ReadText(t.Context(), tc.name, tc.limit); err == nil {
			t.Fatalf("invalid read accepted: %+v", tc)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := catalog.ReadText(ctx, "docs://valid", 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	for _, name := range []string{"docs://../valid", "docs://a/../../valid", "docs:///valid", "skills://x/../valid"} {
		if _, err := catalog.Open(name); err == nil {
			t.Fatalf("traversal accepted: %q", name)
		}
	}
}

func TestDiskSourceRejectsReplacementSymlinkEscape(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	file := filepath.Join(dir, "guide.md")
	if err := os.WriteFile(file, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(secret, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	catalog := resource.New()
	if err := catalog.Mount(t.Context(), "docs://", resource.Disk(dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, file); err != nil {
		t.Fatal(err)
	}
	if got, err := catalog.ReadText(t.Context(), "docs://guide.md", 100); err == nil {
		t.Fatalf("symlink escape returned %q", got)
	}
}

func TestWorkspaceCatalogDelegatesOrdinaryPaths(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "ordinary.txt")
	if err := os.WriteFile(name, []byte("ordinary content"), 0600); err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	catalog := resource.NewWorkspace(files)
	for _, path := range []string{"ordinary.txt", name} {
		got, err := catalog.ReadText(t.Context(), path, 100)
		if err != nil || got != "ordinary content" {
			t.Fatalf("ordinary read %q: %q %v", path, got, err)
		}
		info, err := catalog.Stat(path)
		if err != nil || info.Size() != 16 {
			t.Fatalf("ordinary stat %q: %+v %v", path, info, err)
		}
		file, err := catalog.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(file)
		closeErr := file.Close()
		if err != nil || closeErr != nil || string(data) != "ordinary content" {
			t.Fatalf("ordinary open %q: %q %v %v", path, data, err, closeErr)
		}
	}
	if err := catalog.Mount(t.Context(), "docs://", fstest.MapFS{"guide.md": &fstest.MapFile{Data: []byte("namespace content")}}); err != nil {
		t.Fatal(err)
	}
	if got, err := catalog.ReadText(t.Context(), "docs://guide.md", 100); err != nil || got != "namespace content" {
		t.Fatalf("namespace shadowed by delegation: %q %v", got, err)
	}
	if err := files.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.ReadText(t.Context(), "ordinary.txt", 100); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("delegation bypassed borrowed workspace lifecycle: %v", err)
	}
}
