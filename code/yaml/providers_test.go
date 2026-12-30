package yaml_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func TestHarnessShellEnvironmentAcrossDefinitions(t *testing.T) {
	t.Setenv("ZENLOOP_ALLOWED", "visible")
	t.Setenv("ZENLOOP_OTHER", "also-visible")
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: fake}\ntools: [bash]\nsubagents: [child]\n")
	writeHarnessFile(t, dir, ".zenloop/agents/child.md", "---\nname: child\ndescription: Helper\ntools: [bash]\nsubagents: []\n---\nHelp.")
	cfg, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return harnessModel(nil), nil }})
	if err != nil {
		t.Fatal(err)
	}
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	for _, def := range []*sdk.Agent{cfg.Root, cfg.Root.Subagents[0]} {
		var shellTool tool.Tool
		for _, item := range def.Tools {
			if item.Definition().Name == "bash" {
				shellTool = item
			}
		}
		if shellTool == nil {
			t.Fatal("missing shell")
		}
		raw, _ := json.Marshal(map[string]string{"command": `printf '%s|%s' "$ZENLOOP_ALLOWED" "$ZENLOOP_OTHER"`})
		text, err := shellTool.Execute(tool.Context{Context: t.Context(), Files: files}, raw)
		if err != nil {
			t.Fatal(err)
		}
		var out shell.ShellOutput
		if err := json.Unmarshal(text.Data, &out); err != nil {
			t.Fatal(err)
		}
		if out.Stdout != "visible|also-visible" {
			t.Fatalf("%s environment: %q", def.Name, out.Stdout)
		}
	}
}

func TestBackgroundShellInheritsProcessEnvironment(t *testing.T) {
	t.Setenv("ZENLOOP_ALLOWED", "visible")
	t.Setenv("OPENAI_API_KEY", "private")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	session, err := codeyaml.NewSession(ctx, codeyaml.SessionConfig{WorkingDir: t.TempDir(), Model: harnessModel(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"}), StopReason: model.Complete}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	job, err := session.StartTool("bash", json.RawMessage(`{"command":"printf '%s|%s' \"$ZENLOOP_ALLOWED\" \"$OPENAI_API_KEY\""}`))
	if err != nil {
		t.Fatal(err)
	}
	text, err := job.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out shell.ShellOutput
	if err = json.Unmarshal([]byte(text.Data), &out); err != nil {
		t.Fatal(err)
	}
	if out.Stdout != "visible|private" {
		t.Fatalf("background environment=%q", out.Stdout)
	}
	if err = session.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestOpenRouterRoutingReachesProvider(t *testing.T) {
	if !slices.Contains(code.Providers(), "openrouter") {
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

func TestNativeModelFieldsLoadAndBind(t *testing.T) {
	for _, tc := range []struct{ provider, field string }{{"openai", "reasoning_effort"}, {"anthropic", "effort"}, {"google", "thinking_level"}, {"inception", "reasoning_effort"}, {"openrouter", "reasoning_effort"}} {
		t.Run(tc.provider, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", fmt.Sprintf("model: {client: %s, id: test, %s: high}\ncompaction: {enabled: false}\n", tc.provider, tc.field))
			calls := 0
			setup, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: func(_ context.Context, d code.ModelDefinition) (model.Model, error) {
				calls++
				got := d.ReasoningEffort
				if tc.field == "effort" {
					got = d.Effort
				}
				if tc.field == "thinking_level" {
					got = d.ThinkingLevel
				}
				if got != "high" || d.Client != tc.provider {
					t.Fatalf("selection lost: %+v", d)
				}
				return &apiModelForReasoning{}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			if calls != 1 || setup.Root == nil || setup.Config.WorkingDir != dir {
				t.Fatalf("setup=%+v calls=%d", setup, calls)
			}
		})
	}
}

type apiModelForReasoning struct{}

func (*apiModelForReasoning) ModelID() string { return "test" }
func (*apiModelForReasoning) Generate(context.Context, model.Request) (model.Response, error) {
	panic("construction must not infer")
}

func TestRetiredNestedEffortYAMLRejected(t *testing.T) {
	for _, tc := range []struct{ provider, options string }{{"openai", "{reasoning: {effort: high}}"}, {"anthropic", "{output_config: {effort: high}}"}, {"google", "{thinking_level: high}"}, {"inception", "{reasoning_effort: high}"}} {
		t.Run(tc.provider, func(t *testing.T) {
			if !slices.Contains(code.Providers(), tc.provider) {
				t.Skip("provider not compiled")
			}
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", fmt.Sprintf("model: {client: %s, id: test, options: %s}\n", tc.provider, tc.options))
			_, err := codeyaml.Load(t.Context(), dir)
			if err == nil || !strings.Contains(err.Error(), "field") {
				t.Fatalf("retired field accepted: %v", err)
			}
		})
	}
}

func TestSeparateCompactionModelPreservesNativeFields(t *testing.T) {
	for _, tc := range []struct{ provider, field string }{{"openai", "reasoning_effort"}, {"anthropic", "effort"}, {"google", "thinking_level"}, {"inception", "reasoning_effort"}, {"openrouter", "reasoning_effort"}} {
		t.Run(tc.provider, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", fmt.Sprintf("model: {client: %s, id: active}\ncompaction:\n  enabled: true\n  input_window_tokens: 10000\n  summary_input_window_tokens: 10000\n  model: {client: %s, id: summary, %s: high}\n", tc.provider, tc.provider, tc.field))
			calls := map[string]int{}
			_, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: func(_ context.Context, d code.ModelDefinition) (model.Model, error) {
				calls[d.ID]++
				value := d.ReasoningEffort
				if tc.field == "effort" {
					value = d.Effort
				}
				if tc.field == "thinking_level" {
					value = d.ThinkingLevel
				}
				if d.ID == "summary" && value != "high" {
					t.Fatalf("summary setting lost: %+v", d)
				}
				if d.ID == "active" && value != "" {
					t.Fatalf("summary setting leaked to active model: %+v", d)
				}
				return harnessModel(func(context.Context, model.Request) (model.Response, error) {
					t.Error("construction invoked inference")
					return model.Response{}, nil
				}), nil
			}})
			if err != nil || calls["active"] != 1 || calls["summary"] != 1 {
				t.Fatalf("calls=%v err=%v", calls, err)
			}
		})
	}
}

const outputSchemaYAML = "output_schema: {type: object, properties: {answer: {type: integer}}, required: [answer], additionalProperties: false}\n"

func TestOutputSchemaConfigBelongsToEachAgent(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {id: fake}\ntools: []\nsubagents: [plain, structured]\n"+outputSchemaYAML)
	writeHarnessFile(t, dir, ".zenloop/agents/plain.md", "---\nname: plain\ndescription: Plain child\nsubagents: []\n---\nPlain prompt\n")
	writeHarnessFile(t, dir, ".zenloop/agents/structured.md", "---\nname: structured\ndescription: Structured child\nsubagents: []\n"+strings.ReplaceAll(outputSchemaYAML, "answer", "child_answer")+"---\nStructured prompt\n")
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(nil), ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) { return harnessModel(nil), nil }}
	loaded, err := loadEffectiveSession(t, t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Root.OutputSchema == nil || loaded.Root.Subagents[0].OutputSchema != nil || loaded.Root.Subagents[1].OutputSchema == nil {
		t.Fatalf("incorrect schema configuration: %+v", loaded.Root)
	}
	if _, ok := loaded.Root.Subagents[1].OutputSchema["properties"].(map[string]any)["child_answer"]; !ok {
		t.Fatal("child schema replaced by root schema")
	}
	override := map[string]any{"type": "object", "properties": map[string]any{"override": map[string]any{"type": "boolean"}}}
	cfg.RootOverrides.OutputSchema = &override
	loaded, err = loadEffectiveSession(t, t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	override["properties"].(map[string]any)["mutation"] = true
	if _, ok := loaded.Root.OutputSchema["properties"].(map[string]any)["override"]; !ok {
		t.Fatal("root override missing")
	}
	if _, ok := loaded.Root.OutputSchema["properties"].(map[string]any)["mutation"]; ok {
		t.Fatal("root schema aliases override")
	}
	if loaded.Root.Subagents[0].OutputSchema != nil {
		t.Fatal("root override leaked to child")
	}
}

func TestOutputSchemaConfigRejectsInvalidSchemas(t *testing.T) {
	for _, value := range []string{"{}", "{type: array}", "{type: object, required: invalid}", "{type: object, '$ref': 'https://external.invalid/schema'}", "null", "{type: object, type: array}"} {
		t.Run(value, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", "tools: []\noutput_schema: "+value+"\n")
			_, err := loadEffectiveSession(t, t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(nil)})
			if err == nil {
				t.Fatal("invalid schema accepted")
			}
		})
	}
}

func TestOutputSchemaReloadSetsAndClears(t *testing.T) {
	dir := t.TempDir()
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "tools: []\ncompaction: {enabled: false}\n")
	calls := 0
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: harnessModel(func(_ context.Context, req model.Request) (model.Response, error) {
		calls++
		if calls == 1 {
			found := false
			for _, tool := range req.Tools().All() {
				if tool.Name() == "submit_result" {
					found = true
				}
			}
			if !found {
				t.Error("reload did not enable submission")
			}
			return model.Response{StopReason: model.ToolCalls, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, ToolCalls: []model.ToolCall{model.NewToolCall(model.ToolCallInput{ID: "result", Name: "submit_result", Arguments: json.RawMessage(`{"answer":7}`)})}})}, nil
		}
		for _, tool := range req.Tools().All() {
			if tool.Name() == "submit_result" {
				t.Error("reload did not clear submission")
			}
		}
		return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "plain"})}, nil
	})}
	s, err := codeyaml.NewSession(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	for _, structured := range []bool{true, false} {
		text := "tools: []\ncompaction: {enabled: false}\n"
		if structured {
			text += outputSchemaYAML
		}
		writeHarnessFile(t, dir, ".zenloop/config.yaml", text)
		op, err := reloadForTest(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		task, err := op.Wait(t.Context())
		if err == nil && task == nil {
			err = s.Start("Continue with the updated configuration.")
		}
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.Wait(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if structured && string(r.Output) != `{"answer":7}` {
			t.Fatalf("missing output: %+v", r)
		}
		if !structured && (r.Output != nil || strings.TrimSpace(r.Text) != "plain") {
			t.Fatalf("output not cleared: %+v", r)
		}
	}
	if calls != 2 {
		t.Fatalf("unexpected calls: %d", calls)
	}
}
