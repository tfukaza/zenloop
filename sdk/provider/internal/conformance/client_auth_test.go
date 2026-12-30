package conformance_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/provider/openrouter"
)

func TestClientConstructionDoesNotAuthenticate(t *testing.T) {
	for _, custom := range []bool{false, true} {
		var calls atomic.Int32
		connection := provider.ConnectionConfig{Credential: credential.FromFunc(func(context.Context) (string, error) { calls.Add(1); return "key", nil })}
		if custom {
			connection = provider.ConnectionConfig{Authenticate: func(context.Context, *http.Request) error { calls.Add(1); return nil }}
		}
		for _, adapter := range generationAdapters() {
			client, err := adapter.newClient(connection, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.SelectModel(adapter.config("test")); err != nil {
				t.Fatal(err)
			}
			clients, err := model.NewClientSet(map[string]model.Client{"company": client})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := clients.SelectModel("company", adapter.config("test")); err != nil {
				t.Fatal(err)
			}
		}
		if calls.Load() != 0 {
			t.Fatal("constructing or selecting invoked authentication")
		}
	}
}

func TestAuthenticationCancellationDoesNotReachProvider(t *testing.T) {
	for _, custom := range []bool{false, true} {
		t.Run(map[bool]string{false: "key", true: "request"}[custom], func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
			t.Cleanup(server.Close)
			entered := make(chan struct{}, 1)
			wait := func(ctx context.Context) error { entered <- struct{}{}; <-ctx.Done(); return ctx.Err() }
			connection := provider.ConnectionConfig{Credential: credential.FromFunc(func(ctx context.Context) (string, error) { return "", wait(ctx) })}
			if custom {
				connection = provider.ConnectionConfig{Authenticate: func(ctx context.Context, _ *http.Request) error { return wait(ctx) }}
			}
			client, err := openai.NewClient(openai.ClientConfig{Connection: connection, BaseURL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			bound, err := client.SelectModel(openai.ModelConfig{Model: "test"})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := bound.Generate(ctx, model.NewRequest(model.RequestInput{})); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if len(entered) != 0 {
				t.Fatal("pre-cancelled request invoked callback")
			}
			ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
			done := make(chan error, 1)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				_, err := bound.Generate(ctx, model.NewRequest(model.RequestInput{}))
				done <- err
			}()
			t.Cleanup(func() { cancel(); <-finished })
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("callback did not enter")
			}
			cancel()
			// Cleanup joins the request even when an assertion fails.
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("callback ignored cancellation")
			}
			if calls.Load() != 0 {
				t.Fatal("cancelled authentication reached provider")
			}
		})
	}
}

// generationAdapter builds one adapter's client and model configuration for
// tests that run the same scenario on every adapter.
type generationAdapter struct {
	name      string
	newClient func(connection provider.ConnectionConfig, baseURL string, httpClient *http.Client) (model.Client, error)
	config    func(modelID string) model.Config
}

func generationAdapters() []generationAdapter {
	return []generationAdapter{
		{"openai", func(connection provider.ConnectionConfig, baseURL string, httpClient *http.Client) (model.Client, error) {
			return openai.NewClient(openai.ClientConfig{Connection: connection, BaseURL: baseURL, HTTPClient: httpClient})
		}, func(id string) model.Config { return openai.ModelConfig{Model: id} }},
		{"anthropic", func(connection provider.ConnectionConfig, baseURL string, httpClient *http.Client) (model.Client, error) {
			return anthropic.NewClient(anthropic.ClientConfig{Connection: connection, BaseURL: baseURL, HTTPClient: httpClient})
		}, func(id string) model.Config { return anthropic.ModelConfig{Model: id} }},
		{"google", func(connection provider.ConnectionConfig, baseURL string, httpClient *http.Client) (model.Client, error) {
			return google.NewClient(google.ClientConfig{Connection: connection, BaseURL: baseURL, HTTPClient: httpClient})
		}, func(id string) model.Config { return google.ModelConfig{Model: id} }},
		{"inception", func(connection provider.ConnectionConfig, baseURL string, httpClient *http.Client) (model.Client, error) {
			return inception.NewClient(inception.ClientConfig{Connection: connection, BaseURL: baseURL, HTTPClient: httpClient})
		}, func(id string) model.Config { return inception.ModelConfig{Model: id} }},
		{"openrouter", func(connection provider.ConnectionConfig, baseURL string, httpClient *http.Client) (model.Client, error) {
			return openrouter.NewClient(openrouter.ClientConfig{Connection: connection, BaseURL: baseURL, HTTPClient: httpClient})
		}, func(id string) model.Config { return openrouter.ModelConfig{Model: id} }},
	}
}

func generationAdapterNamed(tb testing.TB, name string) generationAdapter {
	tb.Helper()
	for _, adapter := range generationAdapters() {
		if adapter.name == name {
			return adapter
		}
	}
	tb.Fatalf("unknown adapter %q", name)
	return generationAdapter{}
}

func (a generationAdapter) bind(connection provider.ConnectionConfig, baseURL string, httpClient *http.Client, modelID string) (model.Model, error) {
	client, err := a.newClient(connection, baseURL, httpClient)
	if err != nil {
		return nil, err
	}
	return client.SelectModel(a.config(modelID))
}

func bindOpenAIModel(connection openai.ClientConfig, config openai.ModelConfig) (*openai.Model, error) {
	client, err := openai.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*openai.Model), nil
}
func bindAnthropicModel(connection anthropic.ClientConfig, config anthropic.ModelConfig) (*anthropic.Model, error) {
	client, err := anthropic.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*anthropic.Model), nil
}
func bindGoogleModel(connection google.ClientConfig, config google.ModelConfig) (*google.Model, error) {
	client, err := google.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*google.Model), nil
}
func bindInceptionModel(connection inception.ClientConfig, config inception.ModelConfig) (*inception.Model, error) {
	client, err := inception.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*inception.Model), nil
}
func bindOpenRouterModel(connection openrouter.ClientConfig, config openrouter.ModelConfig) (*openrouter.Model, error) {
	client, err := openrouter.NewClient(connection)
	if err != nil {
		return nil, err
	}
	m, err := client.SelectModel(config)
	if err != nil {
		return nil, err
	}
	return m.(*openrouter.Model), nil
}

func TestConfiguredModelID(t *testing.T) {
	for _, adapter := range generationAdapters() {
		t.Run(adapter.name, func(t *testing.T) {
			id := adapter.name + "/configured-model"
			m, err := adapter.bind(provider.EnvironmentConnection(), "", nil, id)
			if err != nil {
				t.Fatal(err)
			}
			if m.ModelID() != id {
				t.Fatalf("ModelID=%q, want %q", m.ModelID(), id)
			}
		})
	}
}
