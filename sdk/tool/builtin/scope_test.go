package builtin_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestTraversalUsesCallerScopeBeforePaginationAndCounts(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "catalog"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"catalog/a.md", "catalog/b.md", "catalog/c.md", "ordinary.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("needle\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	caller := func(version uint64, grants ...string) tool.Context {
		rules := []workspace.Rule{{Path: "catalog", Tree: true, Container: true}}
		for _, grant := range grants {
			rules = append(rules, workspace.Rule{Path: "catalog/" + grant, Read: true})
		}
		return tool.Context{Context: t.Context(), Files: files.Scoped(workspace.Scope{Revision: version, Rules: rules})}
	}
	ctx := caller(1, "b.md", "c.md")
	glob := builtin.Glob{}
	args := builtin.GlobInput{Path: "catalog", Pattern: "*.md", Limit: new(1)}
	first, err := glob.Run(ctx, args)
	if err != nil || !slices.Equal(first.Paths, []string{"catalog/b.md"}) || first.NextCursor == nil {
		t.Fatalf("first glob = %+v, %v", first, err)
	}
	args.Cursor = *first.NextCursor
	second, err := glob.Run(ctx, args)
	if err != nil || !slices.Equal(second.Paths, []string{"catalog/c.md"}) || second.NextCursor != nil {
		t.Fatalf("second glob = %+v, %v", second, err)
	}
	if _, err := glob.Run(caller(2, "c.md"), args); err == nil {
		t.Fatal("stale glob cursor succeeded")
	}
	counts, err := (builtin.Search{}).Run(ctx, builtin.SearchInput{Path: "catalog", Pattern: "needle", Mode: "count"})
	want := []builtin.SearchCount{{Path: "catalog/b.md", Count: 1}, {Path: "catalog/c.md", Count: 1}}
	if err != nil || !slices.Equal(counts.Counts, want) || counts.SkippedLarge != 0 || counts.SkippedBinary != 0 || counts.Truncated {
		t.Fatalf("search counts = %+v, %v", counts, err)
	}
	for _, path := range []string{"catalog/a.md", "catalog/missing.md"} {
		if _, err := (builtin.ReadFile{}).Run(ctx, builtin.ReadFileInput{Path: path}); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("read %s: %v", path, err)
		}
	}
}
