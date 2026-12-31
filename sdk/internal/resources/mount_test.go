package resources

import (
	"testing"
	"testing/fstest"

	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/skill"
)

func TestMountRefreshPreservesOtherNamespace(t *testing.T) {
	ctx := t.Context()
	docs := func(text string) fstest.MapFS {
		return fstest.MapFS{"readme.md": &fstest.MapFile{Data: []byte(text)}}
	}
	skills := func(text string) []skill.Definition {
		return []skill.Definition{{Name: "review", Source: fstest.MapFS{"SKILL.md": &fstest.MapFile{Data: []byte(text)}}}}
	}
	base, err := Mount(ctx, nil, "", skills("original skill"), docs("original docs"), nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		refreshDocs bool
		wantSkill   string
		wantDocs    string
	}{
		{"docs only", true, "original skill", "updated docs"},
		{"skills only", false, "updated skill", "original docs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view, err := Mount(ctx, nil, "", skills("updated skill"), docs("updated docs"), base, !tc.refreshDocs, tc.refreshDocs)
			if err != nil {
				t.Fatal(err)
			}
			for path, want := range map[string]string{
				"skills://review/SKILL.md": tc.wantSkill,
				"docs://readme.md":         tc.wantDocs,
			} {
				if got, err := view.ReadText(ctx, path, 100); err != nil || got != want {
					t.Errorf("%s = %q, %v; want %q", path, got, err, want)
				}
			}
			if err := view.Mount(ctx, resource.DocsNamespace, docs("another")); err == nil {
				t.Fatal("mounted catalog remained mutable")
			}
		})
	}
	if got, err := base.ReadText(ctx, "docs://readme.md", 100); err != nil || got != "original docs" {
		t.Fatalf("refresh changed original view: %q, %v", got, err)
	}
}
