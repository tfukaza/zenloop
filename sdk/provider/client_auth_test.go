package provider_test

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
)

func TestClientConstructionDoesNotAuthenticate(t *testing.T) {
	for _, custom := range []bool{false, true} {
		var calls atomic.Int32
		connection := provider.ConnectionConfig{Credential: credential.FromFunc(func(context.Context) (string, error) { calls.Add(1); return "key", nil })}
		if custom {
			connection = provider.ConnectionConfig{Authenticate: func(context.Context, *http.Request) error { calls.Add(1); return nil }}
		}
		for _, adapter := range []struct {
			name   string
			create func() (model.Client, error)
			config model.Config
		}{
			{"openai", func() (model.Client, error) { return openai.NewClient(openai.ClientConfig{Connection: connection}) }, openai.ModelConfig{Model: "test"}},
			{"anthropic", func() (model.Client, error) {
				return anthropic.NewClient(anthropic.ClientConfig{Connection: connection})
			}, anthropic.ModelConfig{Model: "test"}},
			{"google", func() (model.Client, error) { return google.NewClient(google.ClientConfig{Connection: connection}) }, google.ModelConfig{Model: "test"}},
			{"inception", func() (model.Client, error) {
				return inception.NewClient(inception.ClientConfig{Connection: connection})
			}, inception.ModelConfig{Model: "test"}},
		} {
			client, err := adapter.create()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.SelectModel(adapter.config); err != nil {
				t.Fatal(err)
			}
			clients, err := model.NewClientSet(map[string]model.Client{"company": client})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := clients.SelectModel("company", adapter.config); err != nil {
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
