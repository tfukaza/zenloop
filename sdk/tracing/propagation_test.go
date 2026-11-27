package tracing_test

import (
	"context"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/tracing"
)

func TestTraceparentValidationAndUnsampledRoundTrip(t *testing.T) {
	const valid = "00-11111111111111111111111111111111-2222222222222222-00"
	type key struct{}
	original, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "retained"))
	defer cancel()
	extracted := tracing.ExtractTraceparent(original, valid)
	expected := tracing.SpanContext{TraceID: strings.Repeat("1", 32), SpanID: strings.Repeat("2", 16)}
	if got := tracing.Context(extracted); got != expected {
		t.Fatalf("unsampled context=%#v", got)
	}
	if got := tracing.Traceparent(extracted); got != valid {
		t.Fatalf("round trip=%q", got)
	}
	if extracted.Value(key{}) != "retained" {
		t.Fatal("lost context values")
	}
	cancel()
	if extracted.Err() != context.Canceled {
		t.Fatal("lost context cancellation")
	}
	for _, value := range []string{
		"00-" + strings.Repeat("0", 32) + "-2222222222222222-00",
		"00-11111111111111111111111111111111-0000000000000000-00",
		"00-" + strings.Repeat("g", 32) + "-2222222222222222-00",
		"00-" + strings.Repeat("A", 32) + "-2222222222222222-00",
		"00-11111111111111111111111111111111-2222222222222222-FF",
		"00-11111111111111111111111111111111-2222222222222222-xx",
		"01-11111111111111111111111111111111-2222222222222222-00",
		valid + "-extra",
	} {
		if got := tracing.ExtractTraceparent(extracted, value); got != extracted {
			t.Errorf("accepted malformed traceparent %q", value)
		}
	}
	for _, identity := range []tracing.SpanContext{
		{TraceID: strings.Repeat("g", 32), SpanID: strings.Repeat("2", 16)},
		{TraceID: strings.Repeat("0", 32), SpanID: strings.Repeat("2", 16)},
		{TraceID: strings.Repeat("1", 32), SpanID: strings.Repeat("0", 16)},
		{TraceID: strings.Repeat("A", 32), SpanID: strings.Repeat("2", 16)},
		{TraceID: strings.Repeat("1", 32)},
	} {
		if got := tracing.Traceparent(tracing.WithContext(original, identity)); got != "" {
			t.Errorf("exported malformed identity %#v: %q", identity, got)
		}
	}
}
