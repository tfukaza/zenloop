package integration_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func sourceModel(name string, client *http.Client, connection provider.ConnectionConfig) (model.Model, error) {
	switch name {
	case "openai":
		return bindOpenAIModel(openai.ClientConfig{Connection: connection, HTTPClient: client, BaseURL: "https://credential.invalid/v1"}, openai.ModelConfig{Model: "fake"})
	case "anthropic":
		return bindAnthropicModel(anthropic.ClientConfig{Connection: connection, HTTPClient: client, BaseURL: "https://credential.invalid"}, anthropic.ModelConfig{Model: "fake"})
	case "google":
		return bindGoogleModel(google.ClientConfig{Connection: connection, HTTPClient: client, BaseURL: "https://credential.invalid"}, google.ModelConfig{Model: "fake"})
	default:
		return bindInceptionModel(inception.ClientConfig{Connection: connection, HTTPClient: client, BaseURL: "https://credential.invalid/v1"}, inception.ModelConfig{Model: "fake"})
	}
}

func TestDynamicCredentialsAtHTTPBoundary(t *testing.T) {
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			for _, name := range credential.EnvironmentVariables(a.name) {
				t.Setenv(name, "ambient-key")
			}
			calls := 0
			current := "key-A"
			expectedPath := a.path
			connection := testConnection(t, current)
			client := &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Path != expectedPath {
					t.Errorf("path=%q want %q", r.URL.Path, expectedPath)
				}
				defer r.Body.Close()
				expected := current
				if a.name != "google" {
					expected = "Bearer " + expected
				}
				if got := r.Header.Get(a.authHeader); got != expected {
					t.Errorf("credential header=%q want %q", got, expected)
				}
				body := a.complete("done")
				if strings.HasSuffix(r.URL.Path, "input_tokens") || strings.HasSuffix(r.URL.Path, "count_tokens") {
					body = `{"input_tokens":7}`
				}
				return boundaryResponse(r, http.StatusOK, io.NopCloser(strings.NewReader(body))), nil
			})}
			m, err := sourceModel(a.name, client, connection)
			if err != nil {
				t.Fatal(err)
			}
			if calls != 0 {
				t.Fatal("constructor resolved source")
			}
			for i, key := range []string{"key-A", "key-B"} {
				current = key
				t.Setenv("ZENLOOP_INTEGRATION_KEY", key)
				if _, err := m.Generate(t.Context(), boundaryRequest()); err != nil {
					t.Fatal(err)
				}
				if calls != i+1 {
					t.Fatalf("requests=%d", calls)
				}
			}
			counter := m.(model.InputTokenCounter)
			if a.name == "openai" {
				expectedPath = "/v1/responses/input_tokens"
			}
			if a.name == "anthropic" {
				expectedPath = "/v1/messages/count_tokens"
			}
			count, countErr := counter.CountInputTokens(t.Context(), boundaryRequest())
			if a.name == "openai" || a.name == "anthropic" {
				if countErr != nil || count.Tokens != 7 || calls != 3 {
					t.Fatalf("count: %v", countErr)
				}
			} else if !errors.Is(countErr, model.ErrTokenCountingUnsupported) || calls != 2 {
				t.Fatalf("unsupported count: %v", countErr)
			}
			beforeCalls := calls
			for _, invalid := range []string{"", "a\nb", strings.Repeat("x", 65537)} {
				current = invalid
				t.Setenv("ZENLOOP_INTEGRATION_KEY", invalid)
				if _, err = m.Generate(t.Context(), boundaryRequest()); err == nil || calls != beforeCalls {
					t.Fatal("invalid key reached transport")
				}
			}
			before := calls
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err = m.Generate(ctx, boundaryRequest()); !errors.Is(err, context.Canceled) || calls != before {
				t.Fatal("canceled request resolved credentials")
			}
		})
	}
}

func TestProviderDefaultEnvironment(t *testing.T) {
	names := map[string]string{"openai": "OPENAI_API_KEY", "anthropic": "ANTHROPIC_API_KEY", "google": "GOOGLE_API_KEY", "inception": "INCEPTION_API_KEY"}
	for _, a := range httpAdapters(t) {
		t.Run(a.name, func(t *testing.T) {
			name := names[a.name]
			t.Setenv(name, "first-key")
			current := "first-key"
			calls := 0
			client := &http.Client{Transport: boundaryTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				defer r.Body.Close()
				expected := current
				if a.name != "google" {
					expected = "Bearer " + expected
				}
				if r.Header.Get(a.authHeader) != expected {
					t.Error("wrong credential header")
				}
				body := a.complete("done")
				if strings.HasSuffix(r.URL.Path, "input_tokens") || strings.HasSuffix(r.URL.Path, "count_tokens") {
					body = `{"input_tokens":7}`
				}
				return boundaryResponse(r, http.StatusOK, io.NopCloser(strings.NewReader(body))), nil
			})}
			m, err := sourceModel(a.name, client, provider.EnvironmentConnection())
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"first-key", "second-key"} {
				current = key
				t.Setenv(name, key)
				if _, err := m.Generate(t.Context(), boundaryRequest()); err != nil {
					t.Fatal(err)
				}
			}
			if calls != 2 {
				t.Fatalf("requests=%d", calls)
			}
			if a.name == "openai" || a.name == "anthropic" {
				count, err := m.(model.InputTokenCounter).CountInputTokens(t.Context(), boundaryRequest())
				if err != nil || count.Tokens != 7 || calls != 3 {
					t.Fatalf("count=%v err=%v requests=%d", count, err, calls)
				}
			}
			before := calls
			t.Setenv(name, "private\ninvalid")
			if _, err := m.Generate(t.Context(), boundaryRequest()); err == nil || calls != before || strings.Contains(err.Error(), "private") {
				t.Fatal("invalid credential sent or disclosed")
			}
		})
	}
}
