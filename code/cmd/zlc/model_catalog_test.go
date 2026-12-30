package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

type catalogTestTransport func(*http.Request) (*http.Response, error)

func (f catalogTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestCLITerraWithDefaultCompaction(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "")
	t.Setenv("OPENAI_API_KEY", "fixture-only")
	client, err := openai.NewClient(openai.ClientConfig{
		Connection: provider.EnvironmentConnection(),
		HTTPClient: &http.Client{Transport: catalogTestTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
				t.Errorf("unexpected provider request %s %s", r.Method, r.URL.Path)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Repository summary"}]}]}`)),
				Request:    r,
			}, nil
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	useFactories(t, map[string]func(providerOptions) (model.Model, error){
		"openai": func(opts providerOptions) (model.Model, error) {
			return client.SelectModel(openai.ModelConfig{Model: opts.model, MaxOutputTokens: opts.maxOutputTokens})
		},
	})
	var stdout, stderr bytes.Buffer
	err = run(t.Context(), []string{"--cwd", t.TempDir(), "--client", "openai", "--model", "gpt-6.1-terra", "--tool", "read", "--prompt", "Summarize this repository.", "--json"}, strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatalf("run: %v; diagnostics: %s", err, &stderr)
	}
	var got struct {
		Text       string `json:"text"`
		ModelCalls int    `json:"model_calls"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ModelCalls != 1 || got.Text != "Repository summary" {
		t.Fatalf("unexpected result: %+v", got)
	}
}
