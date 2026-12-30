package yaml_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/internal/testfixture"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// rootSettings loads agent settings written as the root section of a project's
// configuration file.
func rootSettings(t *testing.T, settings string) (agentrecipe.AgentConfigUpdate, error) {
	t.Helper()
	var document strings.Builder
	document.WriteString("root:\n")
	for line := range strings.SplitSeq(settings, "\n") {
		if line != "" {
			document.WriteString("  " + line + "\n")
		}
	}
	dir := t.TempDir()
	writeProjectFiles(t, dir, map[string]string{"config.yaml": document.String()})
	config, err := codeyaml.Load(t.Context(), dir)
	return config.Root, err
}

func reloadSubagentsForTest(c tool.Context, current *sdk.Agent) ([]*sdk.Agent, error) {
	patch, err := current.Callbacks.ReloadConfig(c, current)
	if err != nil {
		return nil, err
	}
	return *patch.Subagents, nil
}

func TestPresenceMergeAndOwnership(t *testing.T) {
	file, err := rootSettings(t, `name: example
model:
  client: fake
  id: selected
  max_output_tokens: 99
system_prompt: baseline prompt
tools: [read, bash]
skills: [review]
subagents: [tester]
limits:
  max_model_calls: 8
  model_timeout: 3s
`)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := code.ResolveAgentConfig(code.DefaultAgentConfig(), file)
	if err != nil {
		t.Fatal(err)
	}
	supplied := []string{"write"}
	overrides := agentrecipe.AgentConfigUpdate{
		Model:        agentrecipe.ModelOverrides{ID: new("root-model"), MaxOutputTokens: new(4096)},
		SystemPrompt: new(""), Tools: &supplied, Skills: new([]string{}), Subagents: new([]string{}),
		Limits: agentrecipe.LimitsOverrides{ToolTimeout: new(7 * time.Second)},
	}
	effective, err := code.ResolveAgentConfig(baseline, overrides)
	if err != nil {
		t.Fatal(err)
	}
	if effective.Name != "example" || effective.SystemPrompt != "" || effective.Model.Client != "fake" || effective.Model.ID != "root-model" || effective.Model.MaxOutputTokens != 4096 {
		t.Fatalf("incorrect merge: %#v", effective)
	}
	if effective.Limits.MaxModelCalls != 8 || effective.Limits.ModelTimeout != 3*time.Second || effective.Limits.ToolTimeout != 7*time.Second || effective.Limits.MaxConcurrentTools != 4 {
		t.Fatalf("limits: %#v", effective.Limits)
	}
	supplied[0] = "bash"
	(*file.Tools)[0] = "write"
	(*file.Skills)[0] = "changed"
	(*file.Subagents)[0] = "changed"
	if !reflect.DeepEqual(effective.Tools, []string{"write"}) || len(effective.Skills) != 0 || len(effective.Subagents) != 0 {
		t.Fatalf("list merge or ownership: %#v", effective)
	}
	copied, err := code.ResolveAgentConfig(baseline)
	if err != nil {
		t.Fatal(err)
	}
	baseline.Tools[0] = "bash"
	baseline.Skills[0] = "changed"
	baseline.Subagents[0] = "changed"
	if !reflect.DeepEqual(copied.Tools, []string{"read", "bash"}) || !reflect.DeepEqual(copied.Skills, []string{"review"}) || !reflect.DeepEqual(copied.Subagents, []string{"tester"}) {
		t.Fatalf("resolved lists alias source: %#v", copied)
	}
}

func testClientSet(t *testing.T, connection provider.ConnectionConfig, baseURL string) *model.ClientSet {
	t.Helper()
	bindings, err := code.ConfigureClients(code.Bindings{}, map[string]code.ClientDefinition{"openai": {Provider: "openai", BaseURL: baseURL, Connection: connection}})
	if err != nil {
		t.Fatal(err)
	}
	return bindings.Clients
}

func TestProjectCredentialDefinitions(t *testing.T) {
	for _, tc := range []struct {
		config string
		valid  bool
	}{

		{"clients: {company: {provider: openai, connection: {credential: {source: env, variable: TEAM_KEY}}}}", true},
		{"clients: {company: {provider: openai, connection: {credential: {source: keychain}}}}", true},
		{"clients: {company: {provider: openai}}", true},
		{"clients: {}", true},
		{"clients: {company: {provider: openai, connection: {credential: {source: env}}}}", true},
		{"clients: {company: {provider: openai, connection: {credential: {source: env, variable: 'a=b'}}}}", false},
		{"clients: {company: {provider: openai, connection: {credential: {source: auto}}}}", false},
		{"clients: {company: {provider: openai, connection: {credential: {source: callback}}}}", false},
		{"clients: {company: {provider: unknown}}", false},
		{"clients: {company: {provider: openai, connection: {credential: {source: command, command: [echo]}}}}", false},
		{"credentials: {openai: {source: env}}", false},
		{"proxy: {}", false},
		{"model: {provider: openai}", false},
		{"model: {client: company, base_url: 'https://example.test'}", false},
		{"clients: PRIVATE_SENTINEL", false},
		{"clients: {company: {provider: openai, connection: {credential: {source: {PRIVATE_SENTINEL: value}}}}}", false},
	} {
		t.Run(tc.config, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(testfixture.RootYAML(tc.config)), 0600); err != nil {
				t.Fatal(err)
			}
			defs, err := codeyaml.LoadClientDefinitions(context.Background(), dir)
			if err != nil && strings.Contains(err.Error(), "PRIVATE_SENTINEL") {
				t.Fatal("configuration leaked secret sentinel")
			}
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
			if tc.valid && len(defs) > 0 && defs["company"].Connection.Credential.Variable != "" && defs["company"].Connection.Credential.Variable != "TEAM_KEY" {
				t.Fatal("wrong environment reference")
			}

		})
	}
}

func TestProjectCredentialsBindRootAndChild(t *testing.T) {
	if !slices.Contains(code.Providers(), "openai") {
		t.Skip("OpenAI not compiled")
	}
	t.Setenv("PROJECT_KEY_A", "project-A")
	t.Setenv("PROJECT_KEY_B", "project-B")
	t.Setenv("OPENAI_API_KEY", "ambient")
	var mu sync.Mutex
	var headers []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"r","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`)
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".zenloop/agents"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/agents/child.md"), []byte("---\nname: child\ndescription: helper\nsubagents: []\n---\nHelp."), 0600); err != nil {
		t.Fatal(err)
	}
	writeConfig := func(variable string) {
		t.Helper()
		text := fmt.Sprintf("clients: {openai: {provider: openai, base_url: %q, connection: {credential: {source: env, variable: %s}}}}\nmodel: {client: openai, id: fake}\nsubagents: [child]\n", server.URL, variable)
		if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(testfixture.RootYAML(text)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig("PROJECT_KEY_A")
	loaded, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	request := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "hello"})}})
	generate := func(m model.Model) {
		t.Helper()
		if _, err := m.Generate(t.Context(), request); err != nil {
			t.Fatal(err)
		}
	}
	generate(loaded.Root.Parameters.Model)
	generate(loaded.Root.Subagents[0].Parameters.Model)
	writeConfig("PROJECT_KEY_B")
	fresh, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	generate(fresh.Root.Parameters.Model)
	generate(loaded.Root.Parameters.Model)
	files, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	refreshed, err := reloadSubagentsForTest(tool.Context{Context: t.Context(), Files: files}, loaded.Root)
	if err == nil {
		t.Fatal("refresh changed retained connection")
	}
	_ = refreshed
	t.Setenv("PROJECT_HOST_KEY", "host")
	override := &provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "PROJECT_HOST_KEY"}}
	host, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Clients: testClientSet(t, *override, server.URL)})
	if err != nil {
		t.Fatal(err)
	}
	generate(host.Root.Parameters.Model)
	generate(host.Root.Subagents[0].Parameters.Model)
	writeConfig("MISSING_ZENLOOP_TEST_KEY")
	t.Setenv("MISSING_ZENLOOP_TEST_KEY", "")
	missing, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatalf("loading resolved credentials: %v", err)
	}
	if _, err = missing.Root.Parameters.Model.Generate(t.Context(), request); err == nil {
		t.Fatal("empty explicit environment key accepted")
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"Bearer project-A", "Bearer project-A", "Bearer project-B", "Bearer project-A", "Bearer host", "Bearer host"}
	if !slices.Equal(headers, want) {
		t.Fatalf("auth headers=%v want=%v", headers, want)
	}
}

// summaryPrimary forces one compaction and accepts the resulting checkpoint.
type summaryPrimary struct{}

func (summaryPrimary) ModelID() string                                   { return "primary" }
func (summaryPrimary) InputContextWindow(context.Context) (int64, error) { return 10000, nil }
func (summaryPrimary) CountInputTokens(_ context.Context, r model.Request) (model.TokenCount, error) {
	n := int64(8500)
	if r.Messages().Len() > 0 && strings.HasPrefix(r.Messages().At(0).Text(), "[Conversation checkpoint]") {
		n = 4000
	}
	return model.TokenCount{Known: true, Tokens: n}, nil
}
func (summaryPrimary) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
}
func TestStandaloneCompactionUsesProjectCredentials(t *testing.T) {
	if !slices.Contains(code.Providers(), "openai") {
		t.Skip("OpenAI not compiled")
	}
	for _, host := range []bool{false, true} {
		t.Run(fmt.Sprint(host), func(t *testing.T) {
			var headers []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				headers = append(headers, r.Header.Get("Authorization"))
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "input_tokens") {
					fmt.Fprint(w, `{"input_tokens":1}`)
					return
				}
				fmt.Fprint(w, `{"id":"s","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"checkpoint"}]}]}`)
			}))
			defer server.Close()
			t.Setenv("OPENAI_BASE_URL", server.URL)
			t.Setenv("PROJECT_SUMMARY_KEY", "summary-key")
			t.Setenv("PROJECT_SUMMARY_HOST_KEY", "host-summary")
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
				t.Fatal(err)
			}
			text := "defaults:\n  compaction:\n    model: {client: openai, id: summary}\n    input_window_tokens: 8000\n    summary_input_window_tokens: 10000\nsession:\n  clients: {openai: {provider: openai, connection: {credential: {source: env, variable: PROJECT_SUMMARY_KEY}}}}\n"
			if err := os.WriteFile(filepath.Join(dir, ".zenloop/config.yaml"), []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: summaryPrimary{}}
			expected := "Bearer summary-key"
			if host {
				cfg.Clients = testClientSet(t, provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "PROJECT_SUMMARY_HOST_KEY"}}, server.URL)
				expected = "Bearer host-summary"
			}
			callback, err := codeyaml.LoadCompaction(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if len(headers) != 0 {
				t.Fatal("binding made network requests")
			}
			session, err := sdk.NewSession(t.Context(), &sdk.Agent{Parameters: agentctx.AgentParameters{Model: summaryPrimary{}}, Callbacks: sdk.AgentCallbacks{ManageContext: callback}}, sdk.SessionConfig{WorkingDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close(context.Background())
			err = session.Start(strings.Repeat("source content ", 2400))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = session.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(headers) == 0 {
				t.Fatal("summary model not invoked")
			}
			for _, header := range headers {
				if header != expected {
					t.Fatalf("authorization=%q want %q", header, expected)
				}
			}
		})
	}
}

func TestExecutionSettingsInheritanceAndOwnership(t *testing.T) {
	input, err := rootSettings(t, "execution:\n  bash:\n    mode: model-choice\n    lifetime: task\n    timeout: 15m\n")
	if err != nil {
		t.Fatal(err)
	}
	base, err := code.ResolveAgentConfig(code.DefaultAgentConfig(), input)
	if err != nil {
		t.Fatal(err)
	}
	child, err := rootSettings(t, "tools: [read]\nexecution:\n  bash:\n    mode: background-only\n")
	if err != nil {
		t.Fatal(err)
	}
	selected, err := code.ResolveAgentConfig(base, child)
	if err != nil {
		t.Fatal(err)
	}
	policy := selected.Execution["bash"]
	if policy.Mode != "background-only" || policy.Lifetime != "task" || policy.Timeout != 15*time.Minute {
		t.Fatalf("policy: %+v", policy)
	}
	*input.Execution["bash"].Lifetime = "session"
	base.Execution["bash"] = code.ExecutionDefinition{}
	if selected.Execution["bash"] != policy {
		t.Fatal("execution policy aliases input")
	}
}

func TestInvalidExecutionSettings(t *testing.T) {
	for name, text := range map[string]string{
		"mode":               "execution: {bash: {mode: parallel}}",
		"lifetime":           "execution: {bash: {lifetime: forever}}",
		"timeout":            "execution: {bash: {timeout: -1s}}",
		"unknown tool":       "execution: {unknown: {mode: foreground-only}}",
		"control background": "execution: {wait_tool: {mode: model-choice}}",
		"unknown option":     "execution: {bash: {speed: fast}}",
	} {
		t.Run(name, func(t *testing.T) {
			o, err := rootSettings(t, text)
			if err == nil {
				_, err = code.BindSession(t.Context(), code.Config{Root: o}, code.Bindings{Model: connectionTestModel{}})
			}
			if err == nil {
				t.Fatal("invalid execution policy accepted")
			}
		})
	}
}

func TestZeroExecutionTimeoutInheritsAgentTimeout(t *testing.T) {
	o, err := rootSettings(t, "execution: {bash: {timeout: 0s}}")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := code.ResolveAgentConfig(code.DefaultAgentConfig(), o)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Execution["bash"].Timeout != 0 {
		t.Fatal("explicit zero lost")
	}
}

func TestHostClientsOverrideProjectNamesAndOptions(t *testing.T) {
	if !slices.Contains(code.Providers(), "openai") || !slices.Contains(code.Providers(), "anthropic") {
		t.Skip("requires OpenAI and Anthropic")
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct {
			Model string `json:"model"`
			Text  struct {
				Verbosity string `json:"verbosity"`
			} `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Model != "second" || body.Text.Verbosity != "low" {
			t.Errorf("host settings not applied: %+v", body)
		}
		if r.Header.Get("Authorization") != "Bearer host" {
			t.Error("wrong host authentication")
		}
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"host"}]}]}`)
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	text := "session:\n  clients:\n    project: {provider: anthropic}\ndefaults:\n  model: {client: host, id: first, options: {text: {verbosity: low}}}\n  compaction: {enabled: false}\n  tools: []\n"
	path := filepath.Join(dir, ".zenloop/config.yaml")
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := openai.NewClient(openai.ClientConfig{BaseURL: server.URL, Connection: provider.ConnectionConfig{Credential: credential.FromFunc(func(context.Context) (string, error) { return "host", nil })}})
	if err != nil {
		t.Fatal(err)
	}
	clients, _ := model.NewClientSet(map[string]model.Client{"host": client})
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Clients: clients}
	session, err := codeyaml.NewSession(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close(context.Background()) })
	if session.Clients() != clients || calls.Load() != 0 {
		t.Fatal("host registry replaced or construction performed inference")
	}
	// Model-only reload retains client objects and uses the host's option type.
	text = strings.Replace(text, "id: first", "id: second", 1)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	op, err := reloadForTest(t.Context(), session)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if session.Clients().All()["host"] != client || session.Definition().Parameters.Model.ModelID() != "second" {
		t.Fatal("reload changed client or ignored model")
	}
	if err := session.Start("hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("unexpected request count")
	}
	different, _ := model.NewClientSet(map[string]model.Client{"host": client})
	cfg.Clients = different
	if _, err := reloadForTest(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	if session.Clients() != clients {
		t.Fatal("reload replaced captured host registry")
	}
}

func TestReloadedRefreshToolRetainsProjectClientPolicy(t *testing.T) {
	if !slices.Contains(code.Providers(), "openai") {
		t.Skip("OpenAI not compiled")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".zenloop/agents"), 0700); err != nil {
		t.Fatal(err)
	}
	text := "session:\n  clients:\n    company:\n      provider: openai\n      connection:\n        credential: {source: env, variable: FIRST_KEY}\ndefaults:\n  model: {client: company, id: test}\n  tools: [reload]\n  compaction: {enabled: false}\n  subagents: [child]\n"
	path := filepath.Join(dir, ".zenloop/config.yaml")
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/agents", "child.md"), []byte("---\nname: child\ndescription: helper\nsubagents: []\n---\nHelp."), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := codeyaml.SessionConfig{WorkingDir: dir, Model: connectionTestModel{}}
	session, err := codeyaml.NewSession(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close(context.Background()) })
	clients := session.Clients()
	op, err := reloadForTest(t.Context(), session)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if session.Clients() != clients {
		t.Fatal("unchanged project registry was reconstructed")
	}
	if err := os.WriteFile(path, []byte(strings.Replace(text, "FIRST_KEY", "SECOND_KEY", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	var captured tool.Tool
	for _, candidate := range session.Definition().Tools {
		if candidate.Definition().Name == "reload" {
			captured = candidate
		}
	}
	if captured == nil {
		t.Fatal("refresh tool missing after reload")
	}
	binder, ok := tool.Implementation(captured).(sdk.AgentTool)
	if !ok {
		t.Fatal("refresh tool lost binding")
	}
	bound := binder.BindAgent(session)
	_, err = bound.Execute(tool.Context{Context: t.Context(), Files: session.Files()}, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := session.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Definition().Callbacks.ReloadConfig(t.Context(), session.Definition()); err == nil {
		t.Fatal("captured reload callback bypassed changed project credentials")
	}
	if session.Clients() != clients {
		t.Fatal("failed refresh changed registry")
	}
}

func TestGatewayConfiguration(t *testing.T) {
	if !slices.Contains(code.Providers(), "openai") {
		t.Skip("OpenAI not compiled")
	}
	for _, tc := range []struct {
		name, text string
		valid      bool
	}{
		{"environment", "clients: {openai: {provider: openai, connection: {gateway: {credential: {source: env, variable: GATEWAY_KEY}, url: 'https://gateway.example/v1'}}}}", true},
		{"keychain", "clients: {openai: {provider: openai, connection: {gateway: {credential: {source: keychain}, url: 'https://gateway.example/v1'}}}}", true},
		{"loopback", "clients: {openai: {provider: openai, connection: {gateway: {credential: {source: none}, url: 'http://127.0.0.1:4000/v1'}}}}", true},
		{"mixed", "credentials: {}\nclients: {openai: {provider: openai, connection: {gateway: {credential: {source: none}, url: 'http://127.0.0.1/v1'}}}}", false},
		{"missing auth", "clients: {openai: {provider: openai, connection: {gateway: {url: 'https://gateway.example/v1'}}}}", false},
		{"empty env", "clients: {openai: {provider: openai, connection: {gateway: {credential: {source: env, variable: ''}, url: 'https://gateway.example/v1'}}}}", false},
		{"variable on none", "clients: {openai: {provider: openai, connection: {gateway: {credential: {source: none, variable: ''}, url: 'http://127.0.0.1/v1'}}}}", false},
		{"remote none", "clients: {openai: {provider: openai, connection: {gateway: {credential: {source: none}, url: 'https://gateway.example/v1'}}}}", false},
		{"remote http", "clients: {openai: {provider: openai, connection: {gateway: {credential: {source: keychain}, url: 'http://gateway.example/v1'}}}}", false},
		{"retired provider", "clients: {openai: {provider: gemini, connection: {gateway: {credential: {source: keychain}, url: 'https://gateway.example'}}}}", false},
		{"helper", "clients: {openai: {provider: openai, connection: {gateway: {credential: {source: command, command: [echo]}, url: 'https://gateway.example'}}}}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeHarnessFile(t, dir, ".zenloop/config.yaml", tc.text)
			_, err := codeyaml.LoadClientDefinitions(t.Context(), dir)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
		})
	}
}

func TestGatewayBindingAndSessionPolicy(t *testing.T) {
	if !slices.Contains(code.Providers(), "openai") {
		t.Skip("OpenAI not compiled")
	}
	t.Setenv("GATEWAY_TEST_KEY", "gateway-A")
	t.Setenv("OPENAI_API_KEY", "upstream-private")
	var mu sync.Mutex
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("X-Goog-Api-Key") != "" {
			t.Error("upstream header reached gateway")
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/gateway/v1/responses/input_tokens" {
			fmt.Fprint(w, `{"input_tokens":7}`)
			return
		}
		fmt.Fprint(w, `{"id":"r","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`)
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".zenloop/agents"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".zenloop/agents", "child.md"), []byte("---\nname: child\ndescription: helper\nsubagents: []\n---\nHelp."), 0600); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("clients:\n  openai:\n    provider: openai\n    connection:\n      gateway: {credential: {source: env, variable: GATEWAY_TEST_KEY}, url: %q}\nmodel: {client: openai, id: fake, input_context_window_tokens: 10000}\nsubagents: [child]\ntools: []\n", server.URL+"/gateway/v1")
	writeHarnessFile(t, dir, ".zenloop/config.yaml", config)
	loaded, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	request := model.NewRequest(model.RequestInput{Messages: []model.Message{model.NewMessage(model.MessageInput{Role: model.User, Text: "hello"})}})
	generate := func(m model.Model) {
		t.Helper()
		if _, err := m.Generate(t.Context(), request); err != nil {
			t.Fatal(err)
		}
	}
	generate(loaded.Root.Parameters.Model)
	generate(loaded.Root.Subagents[0].Parameters.Model)
	counter := loaded.Root.Parameters.Model.(model.InputTokenCounter)
	if count, err := counter.CountInputTokens(t.Context(), request); err != nil || count.Tokens != 7 {
		t.Fatalf("count=%+v error=%v", count, err)
	}
	session, err := sdk.NewSession(t.Context(), loaded.Root, loaded.Config)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	op, err := reloadForTest(t.Context(), session)
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	task, err := op.Wait(waitCtx)
	if err == nil && task == nil {
		err = session.Start("Continue with the updated configuration.")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Wait(waitCtx); err != nil {
		t.Fatal(err)
	}
	refreshed, err := reloadSubagentsForTest(tool.Context{Context: t.Context(), Files: session.Files()}, loaded.Root)
	if err != nil {
		t.Fatal(err)
	}
	generate(refreshed[0].Parameters.Model)
	t.Setenv("GATEWAY_TEST_KEY", "gateway-B")
	generate(loaded.Root.Parameters.Model)
	writeHarnessFile(t, dir, ".zenloop/config.yaml", strings.Replace(config, server.URL, server.URL+"/different", 1))
	if _, err := reloadForTest(t.Context(), session); err == nil {
		t.Fatal("reload changed connection policy")
	}
	writeHarnessFile(t, dir, ".zenloop/config.yaml", "model: {client: openai, id: fake, input_context_window_tokens: 10000}\nsubagents: [child]\ntools: []\n")
	if _, err := reloadForTest(t.Context(), session); err == nil {
		t.Fatal("reload disabled proxy")
	}
	if _, err := reloadSubagentsForTest(tool.Context{Context: t.Context(), Files: session.Files()}, loaded.Root); err == nil {
		t.Fatal("refresh disabled proxy")
	}
	writeHarnessFile(t, dir, ".zenloop/config.yaml", config)
	t.Setenv("GATEWAY_TEST_KEY", "")
	if _, err := loaded.Root.Parameters.Model.Generate(t.Context(), request); err == nil {
		t.Fatal("invalid gateway token fell back")
	}
	if _, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir}); err != nil {
		t.Fatalf("load retrieved gateway token: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"/gateway/v1/responses Bearer gateway-A", "/gateway/v1/responses Bearer gateway-A", "/gateway/v1/responses/input_tokens Bearer gateway-A", "/gateway/v1/responses Bearer gateway-A", "/gateway/v1/responses Bearer gateway-A", "/gateway/v1/responses Bearer gateway-B"}
	if !slices.Equal(requests, want) {
		t.Fatalf("requests=%v", requests)
	}
}

func TestGatewayRejectsBypassingModelConfiguration(t *testing.T) {
	if !slices.Contains(code.Providers(), "openai") {
		t.Skip("OpenAI not compiled")
	}
	dir := t.TempDir()
	prefix := "clients: {openai: {provider: openai, connection: {gateway: {credential: {source: none}, url: 'http://127.0.0.1:4000/v1'}}}}\n"
	for _, modelConfig := range []string{
		"model: {client: openai, id: fake, base_url: 'http://127.0.0.1:5000/v1'}",
		"model: {client: anthropic, id: fake}",
		"model: {client: openai, id: fake}\ncompaction: {model: {client: anthropic, id: summary}}",
	} {
		writeHarnessFile(t, dir, ".zenloop/config.yaml", prefix+modelConfig)
		if _, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir}); err == nil {
			t.Fatal("proxy bypass accepted")
		}
	}
	writeHarnessFile(t, dir, ".zenloop/config.yaml", prefix+"model: {client: openai, id: fake}")
	if _, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Model: connectionTestModel{}}); err == nil {
		t.Fatal("custom model accepted")
	}
	if _, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Subagents: []*sdk.Agent{{Name: "custom", Description: "helper", Parameters: agentctx.AgentParameters{Model: connectionTestModel{}}}}}); err == nil {
		t.Fatal("custom compiled subagent accepted")
	}
	direct, err := code.SelectModel(t.Context(), code.ModelDefinition{Client: "openai", ID: "compiled"}, testClientSet(t, provider.ConnectionConfig{}, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, Subagents: []*sdk.Agent{{Name: "direct", Description: "different policy", Parameters: agentctx.AgentParameters{Model: direct}}}}); err == nil {
		t.Fatal("compiled direct model bypassed proxy policy")
	}
	if _, err := codeyaml.LoadSession(t.Context(), codeyaml.SessionConfig{WorkingDir: dir, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) {
		t.Fatal("custom resolver called")
		return nil, nil
	}}); err == nil {
		t.Fatal("custom resolver accepted")
	}
}

type connectionTestModel struct{}

func (connectionTestModel) ModelID() string { return "custom" }
func (connectionTestModel) Generate(context.Context, model.Request) (model.Response, error) {
	return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
}

func TestDirectConnectionPolicyAcrossCustomRoots(t *testing.T) {
	if !slices.Contains(code.Providers(), "openai") {
		t.Skip("OpenAI not compiled")
	}
	for _, customRoot := range []bool{false, true} {
		t.Run(fmt.Sprint(customRoot), func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, ".zenloop/agents"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".zenloop/agents", "child.md"), []byte("---\nname: child\ndescription: helper\nsubagents: []\n---\nHelp."), 0600); err != nil {
				t.Fatal(err)
			}
			config := func(variable string) string {
				return "clients: {openai: {provider: openai, connection: {credential: {source: env, variable: " + variable + "}}}}\nmodel: {client: openai, id: fake, input_context_window_tokens: 10000}\nsubagents: [child]\ntools: []\n"
			}
			writeHarnessFile(t, dir, ".zenloop/config.yaml", config("DIRECT_KEY_A"))
			compiledPolicy := provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "COMPILED_KEY_B"}}
			compiledModel, err := code.SelectModel(t.Context(), code.ModelDefinition{Client: "openai", ID: "compiled"}, testClientSet(t, compiledPolicy, ""))
			if err != nil {
				t.Fatal(err)
			}
			compiled := &sdk.Agent{Name: "compiled", Description: "application-owned", Parameters: agentctx.AgentParameters{Model: compiledModel}}
			cfg := codeyaml.SessionConfig{WorkingDir: dir, Subagents: []*sdk.Agent{compiled}}
			if customRoot {
				cfg.Model = connectionTestModel{}
			}
			loaded, err := codeyaml.LoadSession(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			session, err := sdk.NewSession(t.Context(), loaded.Root, loaded.Config)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close(context.Background())
			writeHarnessFile(t, dir, ".zenloop/config.yaml", config("DIRECT_KEY_B"))
			cfg.Model = connectionTestModel{}
			if _, err := reloadForTest(t.Context(), session); err == nil {
				t.Fatal("custom root bypassed frozen connection policy")
			}
			if _, err := reloadSubagentsForTest(tool.Context{Context: t.Context(), Files: session.Files()}, loaded.Root); err == nil {
				t.Fatal("custom root refresh changed child policy")
			}
			writeHarnessFile(t, dir, ".zenloop/config.yaml", config("DIRECT_KEY_A"))
			op, err := reloadForTest(t.Context(), session)
			if err != nil {
				t.Fatalf("unchanged connection with application-owned child: %v", err)
			}
			if _, err := op.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			retained := session.Definition().Subagents
			found := false
			for _, child := range retained {
				if child.Name == "compiled" {
					if child.Parameters.Model != compiledModel {
						t.Fatal("compiled child model changed")
					}
					found = true
				}
			}
			if !found {
				t.Fatal("compiled child lost on reload")
			}

		})
	}
}
