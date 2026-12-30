package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openrouter"
	"github.com/tfukaza/zenloop/sdk/provider/typesafe"
)

func TestLiveModelCatalogs(t *testing.T) {
	type reply struct {
		url, body string
	}
	for _, tc := range []struct {
		name, keyHeader, keyValue, lookupID string
		pages                               []reply
		lookup                              reply
		want                                []model.ModelInfo
	}{
		{
			name: "anthropic", keyHeader: "Authorization", keyValue: "Bearer fixture-key",
			lookupID: "claude-latest",
			pages: []reply{
				{"/v1/models", `{"data":[{"id":"claude-long","max_input_tokens":1000000,"max_tokens":128000}],"has_more":true,"last_id":"opaque+&"}`},
				{"/v1/models?after_id=opaque%2B%26", `{"data":[{"id":"claude-preview","max_input_tokens":null,"max_tokens":null}],"has_more":false}`},
			},
			lookup: reply{"/v1/models/claude-latest", `{"id":"claude-long","max_input_tokens":1000000,"max_tokens":128000}`},
			want: []model.ModelInfo{
				{ID: "claude-long", ContextWindowTokens: 1000000, MaxOutputTokens: 128000, SharesContextWithOutput: true},
				{ID: "claude-preview", SharesContextWithOutput: true},
			},
		},
		{
			name: "google", keyHeader: "X-Goog-Api-Key", keyValue: "fixture-key",
			lookupID: "models/gemini-current",
			pages: []reply{
				{"/v1beta/models", `{"models":[{"name":"models/gemini-current","baseModelId":"gemini","inputTokenLimit":1048576,"outputTokenLimit":65536}],"nextPageToken":"opaque+&"}`},
				{"/v1beta/models?pageToken=opaque%2B%26", `{"models":[{"name":"models/gemini-4-neon","inputTokenLimit":1048576,"outputTokenLimit":65536},{"name":"models/gemini-4-hydrogen-001","inputTokenLimit":1048576,"outputTokenLimit":1048576},{"name":"models/gemini-preview","outputTokenLimit":2048}]}`},
			},
			lookup: reply{"/v1beta/models/gemini-current", `{"name":"models/gemini-current","inputTokenLimit":1048576,"outputTokenLimit":65536}`},
			want: []model.ModelInfo{
				{ID: "gemini-current", ContextWindowTokens: 1048576, MaxOutputTokens: 65536},
				{ID: "gemini-4-neon", ContextWindowTokens: 1048576, MaxOutputTokens: 65536, SharesContextWithOutput: true},
				{ID: "gemini-4-hydrogen-001", ContextWindowTokens: 1048576, MaxOutputTokens: 1048576, SharesContextWithOutput: true},
				{ID: "gemini-preview", MaxOutputTokens: 2048},
			},
		},
		{
			name: "inception", keyHeader: "Authorization", keyValue: "Bearer fixture-key",
			lookupID: "mercury-3",
			pages: []reply{
				{"/v1/chat/completions/models", `{"data":[{"id":"mercury-3","context_length":1000000,"max_output_length":131072},{"id":"mercury-preview","context_length":null}]}`},
			},
			want: []model.ModelInfo{
				{ID: "mercury-3", ContextWindowTokens: 1000000, MaxOutputTokens: 131072, SharesContextWithOutput: true},
				{ID: "mercury-preview", SharesContextWithOutput: true},
			},
		},
		{
			name: "openrouter", keyHeader: "Authorization", keyValue: "Bearer fixture-key",
			lookupID: "vendor/latest:free",
			pages: []reply{
				{"/api/v1/models", `{"data":[{"id":"vendor/model","context_length":1048576,"top_provider":{"context_length":262144,"max_completion_tokens":32768}},{"id":"vendor/preview","context_length":130000,"top_provider":{"max_completion_tokens":null}}]}`},
			},
			lookup: reply{"/api/v1/model/vendor/latest:free", `{"data":{"id":"vendor/model","context_length":1048576,"top_provider":{"context_length":262144,"max_completion_tokens":32768}}}`},
			want: []model.ModelInfo{
				{ID: "vendor/model", ContextWindowTokens: 262144, MaxOutputTokens: 32768, SharesContextWithOutput: true},
				{ID: "vendor/preview", SharesContextWithOutput: true},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			responses := map[string]string{}
			for _, page := range tc.pages {
				responses[page.url] = page.body
			}
			if tc.lookup.url != "" {
				responses[tc.lookup.url] = tc.lookup.body
			}
			client := newTestCatalog(t, tc.name, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.Header.Get(tc.keyHeader) != tc.keyValue {
					t.Errorf("unexpected request method or credential")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if tc.name == "anthropic" && r.Header.Get("Anthropic-Version") != "2026-10-21" {
					t.Error("missing Anthropic version")
				}
				switch r.URL.Path {
				case "/v1/models/absent-model", "/v1beta/models/absent-model", "/api/v1/model/vendor/absent-model":
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"error":{"message":"unknown entry"}}`)
					return
				}
				body, ok := responses[r.URL.RequestURI()]
				if !ok {
					t.Errorf("unexpected catalog request %s", r.URL.RequestURI())
					w.WriteHeader(http.StatusNotFound)
					return
				}
				fmt.Fprint(w, body)
			})

			list, err := client.ListModels(t.Context())
			if err != nil || !slices.Equal(list, tc.want) {
				t.Fatalf("ListModels = %+v, %v, want %+v", list, err, tc.want)
			}
			info, err := client.ModelInfo(t.Context(), tc.lookupID)
			if err != nil || info != tc.want[0] {
				t.Fatalf("ModelInfo = %+v, %v, want %+v", info, err, tc.want[0])
			}
			absentID := "absent-model"
			if tc.name == "openrouter" {
				absentID = "vendor/" + absentID
			}
			_, err = client.ModelInfo(t.Context(), absentID)
			if !errors.Is(err, model.ErrModelNotFound) {
				t.Fatalf("unknown model error = %v", err)
			}
			if tc.lookup.url != "" {
				var apiErr *provider.APIError
				if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
					t.Fatalf("unknown model did not retain native API error: %v", err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := client.ListModels(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled list error = %v", err)
			}
		})
	}
}

func TestModelCatalogRejectsRepeatedPageToken(t *testing.T) {
	for _, vendor := range []string{"anthropic", "google"} {
		t.Run(vendor, func(t *testing.T) {
			var requests atomic.Int32
			client := newTestCatalog(t, vendor, func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) > 2 {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if vendor == "anthropic" {
					fmt.Fprint(w, `{"data":[],"has_more":true,"last_id":"stalled"}`)
					return
				}
				fmt.Fprint(w, `{"models":[],"nextPageToken":"stalled"}`)
			})
			_, err := client.ListModels(t.Context())
			if err == nil || !strings.Contains(err.Error(), "pagination did not advance") || requests.Load() != 2 {
				t.Fatalf("stalled pagination made %d requests and returned %v", requests.Load(), err)
			}
		})
	}
}

func newTestCatalog(t *testing.T, vendor string, handler http.HandlerFunc) model.ModelCatalog {
	t.Helper()
	t.Setenv("ZENLOOP_CATALOG_FIXTURE_KEY", "fixture-key")
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	connection := provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "ZENLOOP_CATALOG_FIXTURE_KEY"}}
	var catalog model.ModelCatalog
	var err error
	switch vendor {
	case "anthropic":
		catalog, err = anthropic.NewClient(anthropic.ClientConfig{BaseURL: server.URL, Connection: connection})
	case "google":
		catalog, err = google.NewClient(google.ClientConfig{BaseURL: server.URL, Connection: connection})
	case "inception":
		catalog, err = inception.NewClient(inception.ClientConfig{BaseURL: server.URL + "/v1", Connection: connection})
	case "openrouter":
		catalog, err = openrouter.NewClient(openrouter.ClientConfig{BaseURL: server.URL + "/api/v1", Connection: connection})
	default:
		t.Fatalf("unexpected provider %q", vendor)
	}
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func TestTypeSafeModelCatalog(t *testing.T) {
	client, err := typesafe.NewClient(typesafe.ClientConfig{Connection: provider.EnvironmentConnection()})
	if err != nil {
		t.Fatal(err)
	}
	list, err := client.ListModels(t.Context())
	want := []model.ModelInfo{
		{ID: "jev-1.14.0", ContextWindowTokens: 64000},
		{ID: "jev-1.13.0", ContextWindowTokens: 64000},
	}
	if err != nil || !slices.Equal(list, want) {
		t.Fatalf("ListModels = %+v, %v, want %+v", list, err, want)
	}
	info, err := client.ModelInfo(t.Context(), "jev-latest")
	if err != nil || info != want[0] {
		t.Fatalf("ModelInfo = %+v, %v, want %+v", info, err, want[0])
	}
	custom, err := typesafe.NewClient(typesafe.ClientConfig{
		BaseURL: "https://example.invalid/v1", Connection: provider.EnvironmentConnection(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if models, err := custom.ListModels(t.Context()); err != nil || len(models) != 0 {
		t.Fatalf("custom catalog = %+v, %v", models, err)
	}
	if _, err := custom.ModelInfo(t.Context(), "jev-latest"); !errors.Is(err, model.ErrModelNotFound) {
		t.Fatalf("custom model error = %v", err)
	}
}

func TestModelCatalogRequiresDataEnvelope(t *testing.T) {
	for _, vendor := range []string{"inception", "openrouter"} {
		t.Run(vendor, func(t *testing.T) {
			for _, body := range []string{`{}`, `{"data":[]}`} {
				client := newTestCatalog(t, vendor, func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprint(w, body)
				})
				list, err := client.ListModels(t.Context())
				if (err != nil) != (body == "{}") || len(list) != 0 {
					t.Fatalf("ListModels with %s = %v, %v", body, list, err)
				}
			}
		})
	}
}
