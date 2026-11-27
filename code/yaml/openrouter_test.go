package yaml_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/tfukaza/zenloop/code"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk/model"
)

func TestOpenRouterRoutingReachesProvider(t *testing.T) {
	compiled := false
	for _, name := range code.Providers() {
		if name == "openrouter" {
			compiled = true
		}
	}
	if !compiled {
		t.Skip("OpenRouter not compiled")
	}
	t.Setenv("OPENROUTER_API_KEY", "router-key")
	var received map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" {
			t.Errorf("request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer router-key" {
			t.Error("OpenRouter credential missing")
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"id":"routing-test","choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", fmt.Sprintf(`clients:
  router: {provider: openrouter, base_url: %q}
model:
  client: router
  id: example/model
  reasoning_effort: high
  options:
    provider:
      order: [preferred]
      only: [preferred, backup]
      ignore: [excluded]
      allow_fallbacks: false
      require_parameters: true
      data_collection: deny
      zdr: true
      sort: latency
compaction: {enabled: false}
`, server.URL))
	setup, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	selected := setup.Root.Parameters.Model
	identity := model.IdentityOf(selected)
	if identity.Client != "router" || identity.Provider != "openrouter" || identity.Model != "example/model" {
		t.Fatalf("identity: %+v", identity)
	}
	if _, err := selected.Generate(t.Context(), model.NewRequest(model.RequestInput{})); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"order": []any{"preferred"}, "only": []any{"preferred", "backup"}, "ignore": []any{"excluded"}, "allow_fallbacks": false, "require_parameters": true, "data_collection": "deny", "zdr": true, "sort": "latency"}
	if received["model"] != "example/model" || !reflect.DeepEqual(received["reasoning"], map[string]any{"effort": "high"}) || !reflect.DeepEqual(received["provider"], want) {
		t.Fatalf("request fields: %#v", received)
	}
}
