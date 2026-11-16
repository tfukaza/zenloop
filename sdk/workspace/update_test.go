package workspace_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestUpdateTextValidationAndConcurrentUpdates(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	fs, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fs.Close() })
	failure := errors.New("reject")
	if _, err := fs.UpdateText(t.Context(), "file", 10, func(string) (string, error) { return "changed", failure }); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if _, err := fs.UpdateText(t.Context(), "file", 1, func(string) (string, error) { return "too long", nil }); err == nil {
		t.Fatal("oversized result accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := fs.UpdateText(ctx, "file", 10, func(string) (string, error) { cancel(); return "changed", nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if got, err := fs.ReadText(t.Context(), "file", 10); err != nil || got != "a" {
		t.Fatalf("validation changed file: %q %v", got, err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if _, err := fs.UpdateText(t.Context(), "file", 20, func(s string) (string, error) { return s + "x", nil }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got, err := fs.ReadText(t.Context(), "file", 20); err != nil || got != "axxxxxxxxxxxx" {
		t.Fatalf("lost update: %q %v", got, err)
	}
	if _, err := fs.UpdateText(t.Context(), "missing", 10, func(string) (string, error) { return "new", nil }); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
}

func TestUpdateTextCoordinatesWriteText(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	files := openWorkspace(t, t.TempDir())
	if _, err := files.WriteText(ctx, "file", "original"); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	updated, written := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := files.UpdateText(ctx, "file", 100, func(s string) (string, error) {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
			return s + " updated", nil
		})
		updated <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go func() { _, err := files.WriteText(ctx, "file", "replacement"); written <- err }()
	// Read-only access stays available while the transform holds write ownership.
	if got, err := files.ReadText(ctx, "file", 100); err != nil || got != "original" {
		t.Fatalf("during transform: %q %v", got, err)
	}
	once.Do(func() { close(release) })
	for _, done := range []chan error{updated, written} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if got, err := files.ReadText(ctx, "file", 100); err != nil || got != "replacement" {
		t.Fatalf("write order: %q %v", got, err)
	}
}
