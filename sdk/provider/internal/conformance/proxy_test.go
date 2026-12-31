package conformance_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
)

func TestNativeProxyAdapters(t *testing.T) {
	for _, key := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GOOGLE_API_KEY", "GEMINI_API_KEY", "INCEPTION_API_KEY", "OPENROUTER_API_KEY"} {
		t.Setenv(key, "UPSTREAM_SENTINEL")
	}
	t.Setenv("GATEWAY_TEST_TOKEN", "gateway-token")
	t.Setenv("OPENAI_BASE_URL", "https://upstream.invalid")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-Unwanted: upstream-header")
	routes := map[string]struct{ path, countPath, response string }{
		"openai":     {"responses", "responses/input_tokens", `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`},
		"anthropic":  {"v1/messages", "v1/messages/count_tokens", `{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}`},
		"google":     {"v1beta/interactions", "", `{"status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"done"}]}]}`},
		"inception":  {"chat/completions", "", `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"done"}}]}`},
		"openrouter": {"responses", "", `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`},
	}
	for _, adapter := range generationAdapters() {
		a := routes[adapter.name]
		t.Run(adapter.name, func(t *testing.T) {
			requests := 0
			expectedPath := "/route/" + a.path
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.URL.Path != expectedPath || r.Header.Get("Authorization") != "Bearer gateway-token" || r.Header.Get("X-Goog-Api-Key") != "" || r.Header.Get("X-Unwanted") != "" {
					t.Error("incorrect native proxy route or headers")
				}
				if adapter.name == "anthropic" && r.Header.Get("Anthropic-Version") == "" {
					t.Error("native protocol header missing")
				}
				var raw json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&raw); err != nil || strings.Contains(string(raw), "SENTINEL") {
					t.Error("invalid body or secret disclosure")
				}
				w.Header().Set("Content-Type", "application/json")
				if expectedPath == "/route/"+a.countPath {
					fmt.Fprint(w, `{"input_tokens":7}`)
				} else {
					fmt.Fprint(w, a.response)
				}
			}))
			defer server.Close()
			cfg := provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: server.URL + "/route", Credential: credential.Config{Source: credential.Environment, Variable: "GATEWAY_TEST_TOKEN"}}}
			if _, err := adapter.bind(cfg, "https://override.invalid", nil, "fake"); err == nil {
				t.Fatal("proxy accepted endpoint override")
			}
			m, err := adapter.bind(cfg, "", nil, "fake")
			if err != nil {
				t.Fatal(err)
			}
			if requests != 0 {
				t.Fatal("constructor made request")
			}
			cfg.Gateway.URL = "https://mutated.invalid"
			snapshot := m.(interface {
				ConnectionConfig() provider.ConnectionConfig
			}).ConnectionConfig()
			snapshot.Gateway.Credential.Variable = "WRONG"
			request := model.NewRequest(model.RequestInput{SystemPrompt: "System", Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "Hello"})}})
			response, err := m.Generate(t.Context(), request)
			if err != nil || response.Message.Text() != "done" {
				t.Fatalf("generate: %v", err)
			}
			if a.countPath != "" {
				expectedPath = "/route/" + a.countPath
				count, err := m.(model.InputTokenCounter).CountInputTokens(t.Context(), request)
				if err != nil || count.Tokens != 7 {
					t.Fatalf("count: %v", err)
				}
			}
			want := 1
			if a.countPath != "" {
				want++
			}
			if requests != want {
				t.Fatalf("requests=%d", requests)
			}
		})
	}
}
