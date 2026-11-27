package tracing_test

import (
	"github.com/tfukaza/zenloop/sdk/tracing"
	"testing"
	"unicode/utf8"
)

func TestCaptureNormalizesInvalidUTF8BeforeBudget(t *testing.T) {
	p, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{ToolArguments: true, MaxBytesPerField: 3}})
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"ab\xff\xff", "\xff", "a\xffb"} {
		value, ok := p.Capture(t.Context(), "tool_arguments", input)
		if !ok || !utf8.ValidString(value) || len(value) > 3 {
			t.Fatalf("invalid bounded content %q", value)
		}
	}
}
