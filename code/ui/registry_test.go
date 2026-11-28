package ui

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRegistryCanonicalAndReload(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(t.TempDir(), "projects.json")
	r, err := loadRegistry(state)
	if err != nil {
		t.Fatal(err)
	}
	a, err := r.open(dir)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	b, err := r.open(alias)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != b.ID {
		t.Fatal("duplicate project")
	}
	restored, err := loadRegistry(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(restored.projects) != 1 || restored.projects[0].Path != a.Path {
		t.Fatal("project not restored")
	}
	if _, err = r.open(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("accepted missing directory")
	}
}
