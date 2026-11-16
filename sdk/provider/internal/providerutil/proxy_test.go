package providerutil

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/provider"
)

func TestProxyHTTPAuthenticationAndRotation(t *testing.T) {
	for _, name := range []string{"openai", "anthropic", "google", "inception"} {
		t.Run(name, func(t *testing.T) {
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
			h := HTTP{Provider: name, BaseURL: server.URL + "/native", Client: server.Client(), Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: server.URL + "/native", Credential: credential.Config{Source: credential.Environment, Variable: "TEST_PROXY_KEY"}}}, Headers: http.Header{"Anthropic-Version": []string{"test-version"}}}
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
	h := HTTP{Provider: "google", BaseURL: server.URL, Client: server.Client(), Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: server.URL, Credential: credential.Config{Source: credential.None}}}}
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
	err := credentialFailure{provider: "anthropic", account: "proxy", cause: cause}
	if strings.Contains(err.Error(), "auth login") || !errors.Is(err, cause) {
		t.Fatal("SDK error contains CLI guidance or lost identity")
	}
}
