package workspaceview

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestViewRefreshesWhenWorkspaceRulesOrResourceVersionChanges(t *testing.T) {
	dir := t.TempDir()
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })

	const source = "agent.md"
	if err := os.WriteFile(filepath.Join(dir, source), []byte("instructions"), 0600); err != nil {
		t.Fatal(err)
	}
	var registry Registry
	registry.Reserve(Path{Path: source})
	readable := map[Path]bool{{Path: source}: true}
	var cache Cache
	original := cache.View(files, &registry, readable, 1)
	if again := cache.View(files, &registry, readable, 1); again != original {
		t.Fatal("unchanged rules and resource version did not reuse the view")
	}
	if _, err := original.ReadText(t.Context(), source, 0); err != nil {
		t.Fatalf("source grant did not allow reading: %v", err)
	}

	registry.ReserveHost([]workspace.Rule{{Path: source}})
	restricted := cache.View(files, &registry, readable, 1)
	if restricted.Revision() == original.Revision() {
		t.Fatal("new host reservation reused the earlier view revision")
	}
	if _, err := restricted.ReadText(t.Context(), source, 0); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("host reservation did not override source read access: %v", err)
	}

	refreshed := cache.View(files, &registry, readable, 2)
	if refreshed.Revision() == restricted.Revision() {
		t.Fatal("resource version change reused the earlier view revision")
	}

	other, err := workspace.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if view := cache.View(other, &registry, readable, 2); view.WorkingDir() != other.WorkingDir() {
		t.Fatalf("view points at the old workspace %q", view.WorkingDir())
	}
}
