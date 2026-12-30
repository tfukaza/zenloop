package openai_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/internal/providertest"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func TestOpenAIModelCatalog(t *testing.T) {
	const snapshot = "gpt-5.4-2026-03-05"
	terra := model.ModelInfo{
		ID: "gpt-6.1-terra", ContextWindowTokens: 1050000, MaxInputTokens: 922000,
		MaxOutputTokens: 128000, SharesContextWithOutput: true,
	}
	want := []model.ModelInfo{
		terra,
		{ID: snapshot, ContextWindowTokens: 1050000, MaxOutputTokens: 128000, SharesContextWithOutput: true},
		{ID: "gpt-5.4-2099-01-01"},
		{ID: "ft:private"},
	}
	calls := 0
	client := newCatalogClient(t, "https://api.openai.com/v1", func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/v1/models" {
			t.Fatalf("unexpected lookup %s", r.URL.Path)
		}
		return requestReply(r, http.StatusOK, `{"data":[{"id":"gpt-6.1-terra"},{"id":"gpt-5.4-2026-03-05"},{"id":"gpt-5.4-2099-01-01"},{"id":"ft:private"}]}`), nil
	})
	got, err := client.ModelInfo(t.Context(), terra.ID)
	if err != nil || got != terra || calls != 0 {
		t.Fatalf("local Terra lookup = %+v, %v; HTTP calls = %d", got, err, calls)
	}
	got, err = client.ModelInfo(t.Context(), snapshot)
	if err != nil || got != want[1] || calls != 0 {
		t.Fatalf("local snapshot lookup = %+v, %v; HTTP calls = %d", got, err, calls)
	}
	list, err := client.ListModels(t.Context())
	if err != nil || !reflect.DeepEqual(list, want) || calls != 1 {
		t.Fatalf("model list = %+v, %v; HTTP calls = %d", list, err, calls)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := client.ModelInfo(ctx, terra.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled local lookup = %v", err)
	}
}

func TestOpenAIModelCatalogRemoteLookup(t *testing.T) {
	for _, baseURL := range []string{"https://api.openai.com/v1", "https://custom.test/v1"} {
		t.Run(baseURL, func(t *testing.T) {
			client := newCatalogClient(t, baseURL, func(r *http.Request) (*http.Response, error) {
				switch r.URL.EscapedPath() {
				case "/v1/models":
					return requestReply(r, http.StatusOK, `{"data":[{"id":"gpt-6.1-terra"}]}`), nil
				case "/v1/models/gpt-6.1-terra":
					return requestReply(r, http.StatusOK, `{"id":"gpt-6.1-terra"}`), nil
				case "/v1/models/custom%2Fnew":
					return requestReply(r, http.StatusOK, `{"id":"custom/new"}`), nil
				case "/v1/models/missing":
					return requestReply(r, http.StatusNotFound, `{"error":{"message":"model missing","code":"model_not_found"}}`), nil
				default:
					t.Fatalf("unexpected lookup %s", r.URL.EscapedPath())
					return nil, nil
				}
			})
			info, err := client.ModelInfo(t.Context(), "custom/new")
			if err != nil || info != (model.ModelInfo{ID: "custom/new"}) {
				t.Fatalf("undocumented model = %+v, %v", info, err)
			}
			_, err = client.ModelInfo(t.Context(), "missing")
			var apiErr *provider.APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound || apiErr.Code != "model_not_found" {
				t.Fatalf("missing model error = %v", err)
			}
			if baseURL == "https://custom.test/v1" {
				want := model.ModelInfo{ID: "gpt-6.1-terra"}
				info, err = client.ModelInfo(t.Context(), want.ID)
				if err != nil || info != want {
					t.Fatalf("custom endpoint model = %+v, %v", info, err)
				}
				list, err := client.ListModels(t.Context())
				if err != nil || !reflect.DeepEqual(list, []model.ModelInfo{want}) {
					t.Fatalf("custom endpoint catalog = %+v, %v", list, err)
				}
			}
		})
	}
}

func newCatalogClient(t *testing.T, baseURL string, request providertest.RoundTripper) *openai.Client {
	t.Helper()
	transport := providertest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer test-key" ||
			r.Header.Get("OpenAI-Project") != "test-project" || r.Body != nil {
			t.Fatalf("unexpected catalog request: %s %s", r.Method, r.URL)
		}
		return request(r)
	})
	client, err := openai.NewClient(openai.ClientConfig{
		BaseURL: baseURL, Connection: providertest.Connection(t, "test-key"),
		HTTPClient: &http.Client{Transport: transport}, Headers: http.Header{"Openai-Project": {"test-project"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}
