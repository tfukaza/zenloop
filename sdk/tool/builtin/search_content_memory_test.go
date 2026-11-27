package builtin_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func sparseSearchFixture(t testing.TB, count int) *workspace.FS {
	t.Helper()
	dir := t.TempDir()
	content := "needle\n" + strings.Repeat("x", (1<<20)-7)
	for i := range count {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%03d.txt", i)), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	return files
}

func TestSearchSparseMatchesAcrossLargeFiles(t *testing.T) {
	files := sparseSearchFixture(t, 8)
	data, err := (builtin.Search{}).Execute(tool.Context{Context: t.Context(), Files: files}, json.RawMessage(`{"pattern":"needle"}`))
	if err != nil {
		t.Fatal(err)
	}
	var out builtin.SearchOutput
	if err = json.Unmarshal(data.Data, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Matches) != 8 || out.Truncated || out.SkippedBinary != 0 || out.SkippedLarge != 0 {
		t.Fatalf("result: %v", data)
	}
	for i, match := range out.Matches {
		if match.Path != fmt.Sprintf("%03d.txt", i) || match.Line != 1 || match.Text != "needle" {
			t.Fatalf("match %d: %+v", i, match)
		}
	}
}

func BenchmarkSearchSparseMatches(b *testing.B) {
	files := sparseSearchFixture(b, 200)
	ctx := tool.Context{Context: b.Context(), Files: files}
	args := json.RawMessage(`{"pattern":"needle"}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := (builtin.Search{}).Execute(ctx, args); err != nil {
			b.Fatal(err)
		}
	}
}
