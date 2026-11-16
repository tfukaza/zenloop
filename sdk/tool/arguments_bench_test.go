package tool_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tool"
)

// BenchmarkDecodeArguments measures strict typed decoding of fixed small and
// file-content arguments, excluding schema validation and tool execution.
func BenchmarkDecodeArguments(b *testing.B) {
	type arguments struct {
		Value string `json:"value"`
		Count int64  `json:"count"`
	}
	for _, test := range []struct {
		name string
		size int
	}{{"small", 16}, {"content64KiB", 64 << 10}} {
		b.Run(test.name, func(b *testing.B) {
			want := arguments{Value: strings.Repeat("x", test.size), Count: 9007199254740993}
			raw, err := json.Marshal(want)
			if err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			for b.Loop() {
				var got arguments
				if err := tool.DecodeArguments(raw, &got); err != nil {
					b.Fatal(err)
				}
				if got != want {
					b.Fatalf("decoded arguments differ from the input")
				}
			}
		})
	}
}
