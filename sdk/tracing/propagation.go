package tracing

import (
	"context"
	"encoding/hex"
	"strings"
)

// Traceparent returns the current identity in W3C version 00 format.
func Traceparent(ctx context.Context) string {
	c := Context(ctx)
	if !validID(c.TraceID, 32) || !validID(c.SpanID, 16) {
		return ""
	}
	return "00-" + c.TraceID + "-" + c.SpanID + "-" + hex.EncodeToString([]byte{c.Flags})
}

// ExtractTraceparent accepts version 00 identities only and preserves cancellation.
func ExtractTraceparent(ctx context.Context, value string) context.Context {
	v := strings.Split(value, "-")
	if len(v) != 4 || v[0] != "00" || len(v[1]) != 32 || len(v[2]) != 16 || len(v[3]) != 2 {
		return ctx
	}
	if !validID(v[1], 32) || !validID(v[2], 16) || strings.ToLower(v[3]) != v[3] {
		return ctx
	}
	f, e := hex.DecodeString(v[3])
	if e != nil {
		return ctx
	}
	return WithContext(ctx, SpanContext{TraceID: v[1], SpanID: v[2], Flags: f[0]})
}

type providerKey struct{}

// FromContext returns the provider of the enclosing operation, or nil.
func FromContext(ctx context.Context) *Provider {
	p, _ := ctx.Value(providerKey{}).(*Provider)
	return p
}
