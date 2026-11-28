package yaml

import (
	"context"
	"encoding/json"
	"fmt"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func TestHostClientsOverrideProjectNamesAndOptions(t *testing.T) {
	if !containsProvider("openai") || !containsProvider("anthropic") {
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
	path := filepath.Join(dir, rootConfigPath)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := openai.NewClient(openai.ClientConfig{BaseURL: server.URL, Connection: provider.ConnectionConfig{Credential: credential.FromFunc(func(context.Context) (string, error) { return "host", nil })}})
	if err != nil {
		t.Fatal(err)
	}
	clients, _ := model.NewClientSet(map[string]model.Client{"host": client})
	cfg := SessionConfig{WorkingDir: dir, Clients: clients}
	session, err := NewSession(t.Context(), cfg)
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

func TestClientDefaultsAndExplicitEmpty(t *testing.T) {
	for _, tc := range []struct {
		clients  map[string]code.ClientDefinition
		selected string
		valid    bool
	}{
		{nil, "openai", true},
		{map[string]code.ClientDefinition{}, "openai", false},
		{map[string]code.ClientDefinition{"company": {Provider: "openai"}}, "", true},
		{map[string]code.ClientDefinition{"one": {Provider: "openai"}, "two": {Provider: "openai"}}, "", false},
	} {
		if !containsProvider("openai") {
			t.Skip("OpenAI not compiled")
		}
		_, err := code.BindSession(t.Context(), code.Config{Clients: tc.clients, Root: agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{Client: &tc.selected, ID: new("test")}, Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: t.TempDir()})
		if (err == nil) != tc.valid {
			t.Fatalf("clients=%v selected=%q error=%v", tc.clients, tc.selected, err)
		}
	}
}
func containsProvider(name string) bool {
	for _, p := range code.Providers() {
		if p == name {
			return true
		}
	}
	return false
}

func TestGatewayCompiledHelperUsesSelectedRegistry(t *testing.T) {
	if !containsProvider("openai") {
		t.Skip("OpenAI not compiled")
	}
	client, err := openai.NewClient(openai.ClientConfig{Connection: provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: "http://127.0.0.1:4000/v1", Credential: credential.Config{Source: credential.None}}}})
	if err != nil {
		t.Fatal(err)
	}
	clients, _ := model.NewClientSet(map[string]model.Client{"company": client})
	helper, err := clients.SelectModel("company", openai.ModelConfig{Model: "helper", InputContextWindowTokens: 10000})
	if err != nil {
		t.Fatal(err)
	}
	_, err = code.BindSession(t.Context(), code.Config{Root: agentrecipe.AgentConfigUpdate{Model: agentrecipe.ModelOverrides{Client: new("company"), ID: new("root")}, Compaction: agentrecipe.CompactionOverrides{Enabled: new(false)}}}, code.Bindings{WorkingDir: t.TempDir(), Clients: clients, Subagents: []*sdk.Agent{{Name: "helper", Description: "compiled helper", Parameters: agentctx.AgentParameters{Model: helper}}}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReloadedRefreshToolRetainsProjectClientPolicy(t *testing.T) {
	if !containsProvider("openai") {
		t.Skip("OpenAI not compiled")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, subagentDirectory), 0700); err != nil {
		t.Fatal(err)
	}
	text := "session:\n  clients:\n    company:\n      provider: openai\n      connection:\n        credential: {source: env, variable: FIRST_KEY}\ndefaults:\n  model: {client: company, id: test}\n  tools: [reload]\n  compaction: {enabled: false}\n  subagents: [child]\n"
	path := filepath.Join(dir, rootConfigPath)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, subagentDirectory, "child.md"), []byte("---\nname: child\ndescription: helper\nsubagents: []\n---\nHelp."), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := SessionConfig{WorkingDir: dir, Model: connectionTestModel{}}
	session, err := NewSession(t.Context(), cfg)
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
