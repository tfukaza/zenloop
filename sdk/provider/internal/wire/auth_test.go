package wire

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/provider"
)

type privateAuthError struct{}

func (*privateAuthError) Error() string { return "PRIVATE_SENTINEL" }

func TestAuthenticationFailurePreservesIdentityWithoutRequest(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	t.Cleanup(server.Close)
	cause := &privateAuthError{}
	for _, connection := range []provider.ConnectionConfig{
		{Credential: credential.FromFunc(func(context.Context) (string, error) { return "", cause })},
		{Authenticate: func(context.Context, *http.Request) error { return cause }},
	} {
		h := HTTP{Provider: "openai", BaseURL: server.URL, Connection: connection}
		_, err := h.Post(t.Context(), "responses", map[string]any{}, nil)
		var typed *privateAuthError
		if err == nil || !errors.Is(err, cause) || !errors.As(err, &typed) || strings.Contains(err.Error(), "PRIVATE_SENTINEL") {
			t.Fatalf("unsafe error: %v", err)
		}
	}
	for _, value := range []string{"", "bad\x01value", strings.Repeat("x", credential.MaxBytes+1)} {
		h := HTTP{Provider: "openai", BaseURL: server.URL, Connection: provider.ConnectionConfig{Credential: credential.FromFunc(func(context.Context) (string, error) { return value, nil })}}
		if _, err := h.Post(t.Context(), "responses", map[string]any{}, nil); err == nil {
			t.Fatal("invalid callback key accepted")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("authentication failure reached provider")
	}
}

func TestAuthenticationCallbacksAreConcurrentAndReceiveFinalHeaders(t *testing.T) {
	for _, custom := range []bool{false, true} {
		t.Run(map[bool]string{false: "key", true: "request"}[custom], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			t.Cleanup(cancel)
			entered := make(chan string, 2)
			release := make(chan struct{})
			var once sync.Once
			t.Cleanup(func() { once.Do(func() { close(release) }) })
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Header.Get("Authorization") != "Bearer key" {
					t.Error("authentication header missing")
				}
				w.Write([]byte(`{}`))
			}))
			t.Cleanup(server.Close)
			type contextKey struct{}
			wait := func(c context.Context) error {
				entered <- c.Value(contextKey{}).(string)
				select {
				case <-release:
					return nil
				case <-c.Done():
					return c.Err()
				}
			}
			connection := provider.ConnectionConfig{Credential: credential.FromFunc(func(c context.Context) (string, error) { return "key", wait(c) })}
			if custom {
				connection = provider.ConnectionConfig{Authenticate: func(c context.Context, r *http.Request) error {
					if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Native-Version") != "v1" {
						t.Error("auth ran before ordinary headers")
					}
					if err := wait(c); err != nil {
						return err
					}
					r.Header.Set("Authorization", "Bearer key")
					return nil
				}}
			}
			h := HTTP{Provider: "openai", BaseURL: server.URL, Connection: connection, Headers: http.Header{"Native-Version": []string{"v1"}}}
			var workers sync.WaitGroup
			workers.Add(2)
			t.Cleanup(func() { cancel(); once.Do(func() { close(release) }); workers.Wait() })
			done := make(chan error, 2)
			for _, name := range []string{"first", "second"} {
				go func() {
					defer workers.Done()
					_, err := h.Post(context.WithValue(ctx, contextKey{}, name), "responses", map[string]any{}, nil)
					done <- err
				}()
			}
			names := map[string]bool{}
			for range 2 {
				select {
				case name := <-entered:
					names[name] = true
				case <-ctx.Done():
					t.Fatal("callbacks did not overlap")
				}
			}
			if !names["first"] || !names["second"] {
				t.Fatal("callback contexts mixed")
			}
			once.Do(func() { close(release) })
			for range 2 {
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("request did not finish")
				}
			}
			if requests.Load() != 2 {
				t.Fatal("wrong request count")
			}
		})
	}
}

func TestAuthenticationCanRestoreBodyForSigning(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		data, err := io.ReadAll(r.Body)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != r.Header.Get("X-Signature") {
			t.Errorf("payload changed: %q %v", data, err)
		}
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)
	h := HTTP{Provider: "openai", BaseURL: server.URL, Connection: provider.ConnectionConfig{Authenticate: func(_ context.Context, r *http.Request) error {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			return err
		}
		r.Header.Set("X-Signature", fmt.Sprintf("%x", sha256.Sum256(data)))
		if err := r.Body.Close(); err != nil {
			return err
		}
		body, err := r.GetBody()
		r.Body = body
		return err
	}}}
	if _, err := h.Post(t.Context(), "responses", map[string]any{"native": "preserved"}, nil); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("signer did not send request")
	}
}

func TestProxyHTTPAuthenticationAndRotation(t *testing.T) {
	for _, tc := range []struct{ name, provider, directKeyHeader string }{
		{name: "bearer", provider: "openai"},
		{name: "direct key header", provider: "google", directKeyHeader: "X-Goog-Api-Key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GOOGLE_API_KEY", "GEMINI_API_KEY", "INCEPTION_API_KEY"} {
				t.Setenv(key, "UPSTREAM_SENTINEL")
			}
			t.Setenv("TEST_PROXY_KEY", "gateway-A")
			requests := 0
			expectedKey := "gateway-A"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.URL.Path != "/native/count" {
					t.Errorf("path=%s", r.URL.Path)
				}
				if r.Header.Get("Authorization") != "Bearer "+expectedKey || r.Header.Get("X-Goog-Api-Key") != "" {
					t.Error("wrong proxy authentication")
				}
				if r.Header.Get("Anthropic-Version") != "test-version" {
					t.Error("native header lost")
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["native"] != "preserved" {
					t.Error("native body changed")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"native":"response"}`))
			}))
			defer server.Close()
			h := HTTP{Provider: tc.provider, DirectKeyHeader: tc.directKeyHeader, BaseURL: server.URL + "/native", Client: server.Client(), Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: server.URL + "/native", Credential: credential.Config{Source: credential.Environment, Variable: "TEST_PROXY_KEY"}}}, Headers: http.Header{"Anthropic-Version": []string{"test-version"}}}
			for _, key := range []string{"gateway-A", "gateway-B"} {
				expectedKey = key
				t.Setenv("TEST_PROXY_KEY", key)
				body, err := h.Post(t.Context(), "count", map[string]any{"native": "preserved"}, nil)
				if err != nil || string(body) != `{"native":"response"}` {
					t.Fatalf("proxy request: %v", err)
				}
			}
			t.Setenv("TEST_PROXY_KEY", "")
			if _, err := h.Post(t.Context(), "count", map[string]any{}, nil); err == nil || strings.Contains(err.Error(), "SENTINEL") {
				t.Fatal("empty gateway key accepted or disclosed")
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := h.Post(ctx, "count", map[string]any{}, nil); !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation lost")
			}
			if requests != 2 {
				t.Fatalf("requests=%d", requests)
			}
		})
	}
}

func TestProxyRejectsRedirectAndAllowsExplicitNoAuth(t *testing.T) {
	targetCalls := 0
	redirect := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Goog-Api-Key") != "" {
			t.Error("unauthenticated proxy attached credentials")
		}
		if r.URL.Path == "/target" {
			targetCalls++
			return
		}
		if redirect {
			http.Redirect(w, r, "/target", http.StatusTemporaryRedirect)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	h := HTTP{Provider: "google", DirectKeyHeader: "X-Goog-Api-Key", BaseURL: server.URL, Client: server.Client(), Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: server.URL, Credential: credential.Config{Source: credential.None}}}}
	if _, err := h.Post(t.Context(), "generate", map[string]any{}, nil); err == nil {
		t.Fatal("redirect accepted")
	}
	if targetCalls != 0 {
		t.Fatal("redirect target contacted")
	}
	redirect = false
	if _, err := h.Post(t.Context(), "generate", map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAuthenticationFailureIsSanitized(t *testing.T) {
	cause := &credential.KeychainError{State: credential.KeychainMissing}
	h := HTTP{Provider: "anthropic", BaseURL: "http://unused.invalid", Connection: provider.ConnectionConfig{
		Gateway: &provider.GatewayConfig{Authenticate: func(context.Context, *http.Request) error { return cause }},
	}}
	_, err := h.Post(t.Context(), "messages", nil, nil)
	if !errors.Is(err, cause) || strings.Contains(err.Error(), "auth login") {
		t.Fatal("SDK error contains CLI guidance or lost identity")
	}
}
