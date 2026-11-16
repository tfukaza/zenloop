package sdk

import (
	"fmt"
	"testing"
)

func BenchmarkContextReplacement(b *testing.B) {
	for _, recording := range []bool{false, true} {
		b.Run(fmt.Sprint(recording), func(b *testing.B) {
			var list messageList
			for _, m := range benchmarkRequest(1000).Messages().All() {
				list.appendMessage(m)
			}
			window := list.snapshot()
			editor := newContextEditor(&list, func(f func() error) error { return f() })
			if recording {
				editor.record = func(contextMutation) error { return nil }
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := editor.Replace(window); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
