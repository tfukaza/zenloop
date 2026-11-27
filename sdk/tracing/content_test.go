package tracing_test

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/tracing"
)

func TestContentCaptureDisabledByDefault(t *testing.T) {
	calls := 0
	provider, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{Filter: func(context.Context, tracing.Content) (string, bool) { calls++; return "unexpected", true }}})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"model_input", "model_output", "tool_arguments", "tool_results", "error", "native_replay", "headers", "credentials"} {
		if provider.Captures(kind) {
			t.Errorf("default captures %s", kind)
		}
		if text, keep := provider.Capture(t.Context(), kind, "private-content"); keep || text != "" {
			t.Errorf("default %s capture=(%q,%v)", kind, text, keep)
		}
	}
	if calls != 0 {
		t.Fatalf("disabled capture called filter %d times", calls)
	}
	var disabled *tracing.Provider
	if text, keep := disabled.Capture(t.Context(), "model_input", "private-content"); keep || text != "" {
		t.Fatal("nil provider captured content")
	}
}

func TestContentFilterRunsBeforeTruncation(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, "retained-context")
	original := strings.Repeat("a", 5000) + "secret-after-limit"
	calls := 0
	provider, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{ModelInput: true, MaxBytesPerField: 8, Filter: func(c context.Context, content tracing.Content) (string, bool) {
		calls++
		if c.Value(key{}) != "retained-context" || content.Kind != "model_input" || content.Text != original {
			t.Errorf("filter did not receive full original content and context: kind=%s bytes=%d", content.Kind, len(content.Text))
		}
		return "redacted-long", true
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if text, keep := provider.Capture(ctx, "model_input", original); !keep || text != "redacted" {
		t.Errorf("filtered capture=(%q,%v)", text, keep)
	}
	if calls != 1 {
		t.Fatalf("filter calls=%d", calls)
	}
}

func TestContentFilterRejectionAndPanicDiscardContent(t *testing.T) {
	for _, panicFilter := range []bool{false, true} {
		name := "reject"
		if panicFilter {
			name = "panic"
		}
		t.Run(name, func(t *testing.T) {
			p, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{Errors: true, Filter: func(context.Context, tracing.Content) (string, bool) {
				if panicFilter {
					panic("private-panic")
				}
				return "private-rejected-result", false
			}}})
			if err != nil {
				t.Fatal(err)
			}
			if text, keep := p.Capture(t.Context(), "error", "private-error"); keep || text != "" {
				t.Errorf("rejected content escaped=(%q,%v)", text, keep)
			}
		})
	}
}

func TestContentFieldCapPreservesUTF8(t *testing.T) {
	p, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{ToolResults: true}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, text, want string }{
		{"below", strings.Repeat("a", 4095), strings.Repeat("a", 4095)},
		{"exact", strings.Repeat("a", 4096), strings.Repeat("a", 4096)},
		{"above", strings.Repeat("a", 4097), strings.Repeat("a", 4096)},
		{"split rune", strings.Repeat("a", 4095) + "界", strings.Repeat("a", 4095)},
		{"whole runes", strings.Repeat("界", 1366), strings.Repeat("界", 1365)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, keep := p.Capture(t.Context(), "tool_results", tc.text)
			if !keep || text != tc.want || !utf8.ValidString(text) {
				t.Errorf("capture keep=%v bytes=%d valid=%v wantbytes=%d", keep, len(text), utf8.ValidString(text), len(tc.want))
			}
		})
	}
}

func TestContentRecordBudgetSpansAndEvents(t *testing.T) {
	for _, tc := range []struct {
		name          string
		field, record int
	}{{"defaults", 4096, 16384}, {"configured", 8, 10}} {
		t.Run(tc.name, func(t *testing.T) {
			var starts, ends []tracing.SpanSnapshot
			var events []tracing.Event
			observer := &callbacks{start: func(_ context.Context, s tracing.SpanSnapshot) { starts = append(starts, s) }, end: func(_ context.Context, s tracing.SpanSnapshot) { ends = append(ends, s) }, event: func(_ context.Context, e tracing.Event) { events = append(events, e) }}
			limits := tracing.ContentConfig{ModelInput: true, ModelOutput: true}
			if tc.name == "configured" {
				limits.MaxBytesPerField = tc.field
				limits.MaxBytesPerRecord = tc.record
			}
			p, err := tracing.NewProvider(tracing.Config{Content: limits, Processors: []tracing.Processor{observer}})
			if err != nil {
				t.Fatal(err)
			}
			input, keep := p.Capture(t.Context(), "model_input", strings.Repeat("a", tc.field+1))
			if !keep {
				t.Fatal("input capture disabled")
			}
			output, keep := p.Capture(t.Context(), "model_output", strings.Repeat("b", tc.field+1))
			if !keep {
				t.Fatal("output capture disabled")
			}
			operation := map[string]string{"content.input_a": input, "content.input_b": input, "metadata": "retained"}
			result := map[string]string{"content.output_a": output, "content.output_b": output, "content.output_c": output, "metadata": "retained"}
			ctx, span := p.StartSpan(t.Context(), tracing.Operation{Attributes: operation})
			span.End(tracing.Result{Attributes: result})
			p.Emit(ctx, tracing.Event{Attributes: map[string]string{"content.a": input, "content.b": input, "content.c": output, "content.d": output, "content.e": output, "metadata": "retained"}})
			total := func(maps ...map[string]string) int {
				t.Helper()
				n := 0
				for _, attributes := range maps {
					if attributes["metadata"] != "retained" {
						t.Error("content budget removed safe metadata")
					}
					for key, text := range attributes {
						if strings.HasPrefix(key, "content.") {
							if len(text) > tc.field || !utf8.ValidString(text) {
								t.Errorf("invalid bounded field %s bytes=%d", key, len(text))
							}
							n += len(text)
						}
					}
				}
				return n
			}
			if len(starts) != 1 || len(ends) != 1 || len(events) != 1 {
				t.Fatalf("callbacks starts=%d ends=%d events=%d", len(starts), len(ends), len(events))
			}
			if n := total(starts[0].Operation.Attributes); n > tc.record {
				t.Errorf("start content bytes=%d limit=%d", n, tc.record)
			}
			if n := total(ends[0].Operation.Attributes, ends[0].Result.Attributes); n != tc.record {
				t.Errorf("end content bytes=%d want bounded budget=%d", n, tc.record)
			}
			if n := total(events[0].Attributes); n != tc.record {
				t.Errorf("event content bytes=%d want bounded budget=%d", n, tc.record)
			}
			if operation["content.input_a"] != input || result["content.output_c"] != output {
				t.Error("budget mutated caller attributes")
			}
		})
	}
}

func TestContentRecordBudgetDoesNotSplitRune(t *testing.T) {
	var ended tracing.SpanSnapshot
	observer := &callbacks{end: func(_ context.Context, s tracing.SpanSnapshot) { ended = s }}
	p, err := tracing.NewProvider(tracing.Config{Content: tracing.ContentConfig{ModelInput: true, ModelOutput: true, MaxBytesPerField: 6, MaxBytesPerRecord: 7}, Processors: []tracing.Processor{observer}})
	if err != nil {
		t.Fatal(err)
	}
	input, _ := p.Capture(t.Context(), "model_input", "界界界")
	output, _ := p.Capture(t.Context(), "model_output", "界界界")
	_, span := p.StartSpan(t.Context(), tracing.Operation{Attributes: map[string]string{"content.input": input}})
	span.End(tracing.Result{Attributes: map[string]string{"content.output": output}})
	if ended.Operation.Attributes["content.input"] != "界界" || ended.Result.Attributes["content.output"] != "" {
		t.Errorf("record budget split or overran rune: %+v", ended)
	}
}
