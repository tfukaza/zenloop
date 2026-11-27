package yaml_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/code"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk/model"
)

// Exercise the real YAML -> Code -> SDK constructors for roots and children.
// The proxy uses the same provider-native payload as a direct connection.
func TestPromptCacheConfigurationReachesProvider(t *testing.T) {
	for _, name := range code.Providers() {
		variants := []struct{ name, options, cache string }{{"default", "", ""}}
		if name == "anthropic" {
			variants[0].cache = `{"type":"ephemeral"}`
			variants = append(variants,
				struct{ name, options, cache string }{"one hour", "cache_control: {type: ephemeral, ttl: 1h}", `{"type":"ephemeral","ttl":"1h"}`},
				struct{ name, options, cache string }{"disabled", "disable_prompt_caching: true", ""})
		}
		for _, variant := range variants {
			t.Run(name+"/"+variant.name, func(t *testing.T) {
				var calls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					var body map[string]json.RawMessage
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if variant.cache == "" {
						if _, present := body["cache_control"]; present {
							t.Error("unexpected explicit cache control")
						}
					} else {
						var got, want map[string]string
						if err := json.Unmarshal(body["cache_control"], &got); err != nil {
							t.Error(err)
						}
						if err := json.Unmarshal([]byte(variant.cache), &want); err != nil {
							t.Error(err)
						}
						if !maps.Equal(got, want) {
							t.Errorf("cache_control = %v; want %v", got, want)
						}
					}
					for _, key := range []string{"disable_prompt_caching", "cached_content", "prompt_cache_options", "prompt_cache_key", "prompt_cache_retention"} {
						if _, ok := body[key]; ok {
							t.Errorf("unexpected cache field %s", key)
						}
					}
					w.Header().Set("Content-Type", "application/json")
					switch name {
					case "anthropic":
						fmt.Fprint(w, `{"content":[],"stop_reason":"end_turn"}`)
					case "openai":
						if string(body["store"]) != "false" {
							t.Error("Responses must remain stateless")
						}
						fmt.Fprint(w, `{"output":[],"status":"completed"}`)
					case "google":
						if string(body["store"]) != "false" {
							t.Error("Interactions must remain stateless")
						}
						fmt.Fprint(w, `{"steps":[],"status":"completed"}`)
					case "inception", "openrouter":
						fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
					}
				}))
				defer server.Close()
				dir := t.TempDir()
				if err := os.MkdirAll(filepath.Join(dir, ".zenloop/agents"), 0700); err != nil {
					t.Fatal(err)
				}
				options := ""
				if variant.options != "" {
					options = "\n    options: {" + variant.options + "}"
				}
				text := fmt.Sprintf(`session:
  clients:
    native:
      provider: %s
      connection:
        gateway: {url: %q, credential: {source: none}}
defaults:
  model:
    client: native
    id: test-model%s
  tools: []
  compaction: {enabled: false}
root:
  subagents: [child]
`, name, server.URL, options)
				if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, ".zenloop/agents/child.md"), []byte("---\nname: child\ndescription: Child agent\n---\nInspect carefully.\n"), 0600); err != nil {
					t.Fatal(err)
				}
				cfg, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir})
				if err != nil {
					t.Fatal(err)
				}
				request := model.NewRequest(model.RequestInput{SystemPrompt: "stable guidance", Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "summarize"})}})
				for _, m := range []model.Model{cfg.Root.Parameters.Model, cfg.Root.Subagents[0].Parameters.Model} {
					if _, err := m.Generate(t.Context(), request); err != nil {
						t.Fatal(err)
					}
				}
				if calls.Load() != 2 {
					t.Fatalf("generation requests = %d; want root and child", calls.Load())
				}
			})
		}
	}
}

func TestPromptCacheYAMLRejectsConflictingOptions(t *testing.T) {
	if !slices.Contains(code.Providers(), "anthropic") {
		t.Skip("Anthropic is not compiled")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	text := "defaults:\n  model:\n    client: anthropic\n    id: test-model\n    options: {disable_prompt_caching: true, cache_control: {type: ephemeral}}\n"
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir}); err == nil {
		t.Fatal("conflicting prompt cache options accepted")
	}
}
