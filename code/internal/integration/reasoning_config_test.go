package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/anthropic"
	"github.com/tfukaza/zenloop/sdk/provider/google"
	"github.com/tfukaza/zenloop/sdk/provider/inception"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
)

func TestTopLevelReasoningConfiguration(t *testing.T) {
	for _, name := range []string{"openai", "anthropic", "google", "inception"} {
		t.Run(name, func(t *testing.T) {
			for _, effort := range []string{"", "high"} {
				for _, viaHarness := range []bool{false, true} {
					if viaHarness {
						available := false
						for _, p := range code.Providers() {
							if p == name {
								available = true
							}
						}
						if !available {
							continue
						}
					}
					for _, rawMode := range []string{"none", "different", "same", "sibling"} {
						conflict := rawMode == "different" || rawMode == "same"
						t.Run(effort+"/"+rawMode+map[bool]string{false: "/adapter", true: "/harness"}[viaHarness], func(t *testing.T) {
							var received map[string]any
							server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
								if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
									t.Error(err)
								}
								w.Header().Set("Content-Type", "application/json")
								replies := map[string]string{"openai": `{"status":"completed","output":[]}`, "anthropic": `{"stop_reason":"end_turn","content":[]}`, "google": `{"status":"completed","steps":[]}`, "inception": `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"done"}}]}`}
								_, _ = w.Write([]byte(replies[name]))
							}))
							defer server.Close()
							extra := map[string]json.RawMessage{}
							if conflict {
								switch name {
								case "openai":
									extra["reasoning"] = json.RawMessage(`{"effort":"low"}`)
								case "anthropic":
									extra["output_config"] = json.RawMessage(`{"effort":"low"}`)
								case "google":
									extra["generation_config"] = json.RawMessage(`{"thinking_level":"low"}`)
								case "inception":
									extra["reasoning_effort"] = json.RawMessage(`"low"`)
								}
							}
							if rawMode == "same" {
								for key, raw := range extra {
									extra[key] = json.RawMessage(strings.ReplaceAll(string(raw), "low", "high"))
								}
							}
							if rawMode == "sibling" {
								switch name {
								case "openai":
									extra["reasoning"] = json.RawMessage(`{"future":true}`)
								case "anthropic":
									extra["output_config"] = json.RawMessage(`{"future":true}`)
								case "google":
									extra["generation_config"] = json.RawMessage(`{"future":true}`)
								case "inception":
									extra["future"] = json.RawMessage(`true`)
								}
							}
							var m model.Model
							var err error
							connection := testConnection(t, "test")
							bindings, bindErr := code.ConfigureClients(code.Bindings{}, map[string]code.ClientDefinition{name: {Provider: name, BaseURL: server.URL, Connection: connection}})
							if bindErr != nil {
								t.Fatal(bindErr)
							}
							switch name {
							case "openai":
								cfg := openai.ModelConfig{Model: "test", ReasoningEffort: effort, Options: openai.Options{Reasoning: &openai.ReasoningOptions{Summary: "auto"}, ExtraBody: extra}}
								if viaHarness {
									m, err = code.SelectModel(t.Context(), code.ModelDefinition{Client: name, ID: cfg.Model, ReasoningEffort: cfg.ReasoningEffort, Options: cfg.Options}, bindings.Clients)
								} else {
									client, clientErr := openai.NewClient(openai.ClientConfig{Connection: connection, BaseURL: server.URL})
									if clientErr != nil {
										t.Fatal(clientErr)
									}
									m, err = client.SelectModel(cfg)
								}
							case "anthropic":
								cfg := anthropic.ModelConfig{Model: "test", Effort: effort, Options: anthropic.Options{Thinking: &anthropic.ThinkingOptions{Type: "adaptive"}, OutputConfig: &anthropic.OutputOptions{Format: &anthropic.JSONFormat{Type: "json_schema", Schema: map[string]any{"type": "object"}}}, ExtraBody: extra}}
								if viaHarness {
									m, err = code.SelectModel(t.Context(), code.ModelDefinition{Client: name, ID: cfg.Model, Effort: cfg.Effort, Options: cfg.Options}, bindings.Clients)
								} else {
									client, clientErr := anthropic.NewClient(anthropic.ClientConfig{Connection: connection, BaseURL: server.URL})
									if clientErr != nil {
										t.Fatal(clientErr)
									}
									m, err = client.SelectModel(cfg)
								}
							case "google":
								cfg := google.ModelConfig{Model: "test", ThinkingLevel: effort, Options: google.Options{ThinkingSummaries: "auto", ExtraBody: extra}}
								if viaHarness {
									m, err = code.SelectModel(t.Context(), code.ModelDefinition{Client: name, ID: cfg.Model, ThinkingLevel: cfg.ThinkingLevel, Options: cfg.Options}, bindings.Clients)
								} else {
									client, clientErr := google.NewClient(google.ClientConfig{Connection: connection, BaseURL: server.URL})
									if clientErr != nil {
										t.Fatal(clientErr)
									}
									m, err = client.SelectModel(cfg)
								}
							case "inception":
								cfg := inception.ModelConfig{Model: "test", ReasoningEffort: effort, Options: inception.Options{ReasoningSummary: new(true), ExtraBody: extra}}
								if viaHarness {
									m, err = code.SelectModel(t.Context(), code.ModelDefinition{Client: name, ID: cfg.Model, ReasoningEffort: cfg.ReasoningEffort, Options: cfg.Options}, bindings.Clients)
								} else {
									client, clientErr := inception.NewClient(inception.ClientConfig{Connection: connection, BaseURL: server.URL})
									if clientErr != nil {
										t.Fatal(clientErr)
									}
									m, err = client.SelectModel(cfg)
								}
							}
							if effort != "" && conflict {
								if err == nil {
									t.Fatal("explicit and raw effort accepted")
								}
								return
							}
							if err != nil {
								t.Fatal(err)
							}
							if _, err = m.Generate(t.Context(), model.NewRequest(model.RequestInput{})); err != nil {
								t.Fatal(err)
							}
							want := effort
							if conflict {
								want = "low"
								if rawMode == "same" {
									want = "high"
								}
							}
							if rawMode == "sibling" {
								key := map[string]string{"openai": "reasoning", "anthropic": "output_config", "google": "generation_config"}[name]
								if key != "" {
									if object, ok := received[key].(map[string]any); !ok || object["future"] != true {
										t.Fatalf("raw sibling lost: %+v", received)
									}
								} else if received["future"] != true {
									t.Fatal("raw sibling lost")
								}
							}
							if name == "anthropic" {
								out, ok := received["output_config"].(map[string]any)
								if !ok || out["format"] == nil {
									t.Fatalf("output format lost: %+v", received)
								}
							}
							var got any
							switch name {
							case "openai":
								r := received["reasoning"].(map[string]any)
								got = r["effort"]
								if r["summary"] != "auto" {
									t.Fatal("summary lost")
								}
							case "anthropic":
								if out, ok := received["output_config"].(map[string]any); ok {
									got = out["effort"]
								}
								if received["thinking"].(map[string]any)["type"] != "adaptive" {
									t.Fatal("thinking mode lost")
								}
							case "google":
								g := received["generation_config"].(map[string]any)
								got = g["thinking_level"]
								if g["thinking_summaries"] != "auto" {
									t.Fatal("summaries lost")
								}
							case "inception":
								got = received["reasoning_effort"]
								if received["reasoning_summary"] != true {
									t.Fatal("summary lost")
								}
							}
							if want == "" {
								if got != nil {
									t.Fatalf("omitted effort became %v", got)
								}
							} else if got != want {
								t.Fatalf("effort=%v want %q", got, want)
							}
						})
					}
				}

			}
		})
	}
}
