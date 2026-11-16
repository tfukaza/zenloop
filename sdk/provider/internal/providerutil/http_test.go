package providerutil_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providerutil"
)

const responseLimit = 32 << 20

type responseTransport func(*http.Request) (*http.Response, error)

func (f responseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type countedBody struct {
	remaining, read int
	closed          bool
	err             error
}

func (b *countedBody) Read(p []byte) (int, error) {
	if b.remaining == 0 {
		if b.err != nil {
			return 0, b.err
		}
		return 0, io.EOF
	}
	n := min(len(p), b.remaining)
	clear(p[:n])
	b.remaining -= n
	b.read += n
	return n, nil
}

func (b *countedBody) Close() error { b.closed = true; return nil }

func testHTTP(t *testing.T, client *http.Client, base string) providerutil.HTTP {
	t.Setenv("ZENLOOP_HTTP_TEST_KEY", "test-key")
	return providerutil.HTTP{Provider: "test", BaseURL: base, Client: client,
		Connection: provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_HTTP_TEST_KEY"}}}
}

func TestHTTPResponseSizeLimit(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status, bytes int
		length        int64
	}{
		{"exact limit", http.StatusOK, responseLimit, responseLimit},
		{"oversized success", http.StatusOK, responseLimit + 1024, responseLimit + 1024},
		{"oversized error without length", http.StatusBadGateway, responseLimit + 1024, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &countedBody{remaining: tc.bytes}
			h := testHTTP(t, &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				_ = r.Body.Close()
				return &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: body, ContentLength: tc.length, Request: r}, nil
			})}, "https://provider.invalid")
			data, err := h.Post(t.Context(), "generate", map[string]any{}, nil)
			if tc.bytes == responseLimit {
				if err != nil || len(data) != responseLimit {
					t.Fatalf("exact-limit response: bytes=%d error=%v", len(data), err)
				}
			} else if data != nil || !errors.Is(err, provider.ErrResponseTooLarge) || !strings.Contains(err.Error(), "test:") {
				t.Fatalf("oversized response: bytes=%d error=%v", len(data), err)
			}
			if !body.closed || body.read > responseLimit+1 {
				t.Fatalf("response cleanup or read bound: closed=%v bytes=%d", body.closed, body.read)
			}
		})
	}
}

func TestHTTPRejectsOversizedChunkedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		var chunk [64 << 10]byte
		for remaining := responseLimit + 1; remaining > 0; {
			n, err := w.Write(chunk[:min(len(chunk), remaining)])
			remaining -= n
			if err != nil {
				return
			}
		}
	}))
	defer server.Close()
	h := testHTTP(t, server.Client(), server.URL)
	data, err := h.Post(t.Context(), "count", map[string]any{}, nil)
	if data != nil || !errors.Is(err, provider.ErrResponseTooLarge) {
		t.Fatalf("chunked response: bytes=%d error=%v", len(data), err)
	}
}

func TestHTTPReadErrorsCloseResponse(t *testing.T) {
	for _, failure := range []error{io.ErrUnexpectedEOF, context.Canceled} {
		t.Run(failure.Error(), func(t *testing.T) {
			body := &countedBody{remaining: 16, err: failure}
			h := testHTTP(t, &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				_ = r.Body.Close()
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: body, ContentLength: -1, Request: r}, nil
			})}, "https://provider.invalid")
			data, err := h.Post(t.Context(), "generate", map[string]any{}, nil)
			if data != nil || !errors.Is(err, failure) || !body.closed {
				t.Fatalf("read failure: bytes=%d error=%v closed=%v", len(data), err, body.closed)
			}
		})
	}
}
