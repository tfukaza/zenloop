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
			data, err := (builtin.ReadFile{}).Execute(ctx, input)
			if err != nil {
				b.Fatal(err)
			}
			var out builtin.ReadFileOutput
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
				if _, err := (builtin.ReadFile{}).Execute(ctx, input); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
