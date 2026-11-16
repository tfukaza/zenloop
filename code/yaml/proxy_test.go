package yaml

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/internal/testfixture"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func writeGatewayConfig(t *testing.T, dir, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".agent"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rootConfigPath), []byte(testfixture.RootYAML(text)), 0600); err != nil {
		t.Fatal(err)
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
			writeGatewayConfig(t, dir, tc.text)
			_, err := LoadClientDefinitions(t.Context(), dir)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
		})
	}
	if _, err := parseAgentFile("---\nname: child\ndescription: helper\nproxy: {auth: {source: none}}\n---\nHelp."); err == nil {
		t.Fatal("child proxy accepted")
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
	if err := os.MkdirAll(filepath.Join(dir, subagentDirectory), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, subagentDirectory, "child.md"), []byte("---\nname: child\ndescription: helper\nsubagents: []\n---\nHelp."), 0600); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("clients:\n  openai:\n    provider: openai\n    connection:\n      gateway: {credential: {source: env, variable: GATEWAY_TEST_KEY}, url: %q}\nmodel: {client: openai, id: fake, input_context_window_tokens: 10000}\nsubagents: [child]\ntools: []\n", server.URL+"/gateway/v1")
	writeGatewayConfig(t, dir, config)
	loaded, err := LoadSession(t.Context(), SessionConfig{WorkingDir: dir})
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
	op, err := ReloadSession(t.Context(), session, SessionConfig{WorkingDir: dir})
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
	refreshed, err := (refreshCatalogsTool{}).loadSubagents(tool.Context{Context: t.Context(), Files: session.Files()}, loaded.Root, []string{"child"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	generate(refreshed[0].Parameters.Model)
	t.Setenv("GATEWAY_TEST_KEY", "gateway-B")
	generate(loaded.Root.Parameters.Model)
	changed := provider.ConnectionConfig{Gateway: &provider.GatewayConfig{URL: server.URL + "/different", Credential: credential.Config{Source: credential.Environment, Variable: "GATEWAY_TEST_KEY"}}}
	if _, err := ReloadSession(t.Context(), session, SessionConfig{WorkingDir: dir, Clients: testClientSet(t, changed, "")}); err == nil {
		t.Fatal("reload changed connection policy")
	}
	writeGatewayConfig(t, dir, "model: {client: openai, id: fake, input_context_window_tokens: 10000}\nsubagents: [child]\ntools: []\n")
	if _, err := ReloadSession(t.Context(), session, SessionConfig{WorkingDir: dir}); err == nil {
		t.Fatal("reload disabled proxy")
	}
	if _, err := (refreshCatalogsTool{}).loadSubagents(tool.Context{Context: t.Context(), Files: session.Files()}, loaded.Root, []string{"child"}, nil); err == nil {
		t.Fatal("refresh disabled proxy")
	}
	writeGatewayConfig(t, dir, config)
	t.Setenv("GATEWAY_TEST_KEY", "")
	if _, err := loaded.Root.Parameters.Model.Generate(t.Context(), request); err == nil {
		t.Fatal("invalid gateway token fell back")
	}
	if _, err := LoadSession(t.Context(), SessionConfig{WorkingDir: dir}); err != nil {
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
		writeGatewayConfig(t, dir, prefix+modelConfig)
		if _, err := LoadSession(t.Context(), SessionConfig{WorkingDir: dir}); err == nil {
			t.Fatal("proxy bypass accepted")
		}
	}
	writeGatewayConfig(t, dir, prefix+"model: {client: openai, id: fake}")
	if _, err := LoadSession(t.Context(), SessionConfig{WorkingDir: dir, Model: connectionTestModel{}}); err == nil {
		t.Fatal("custom model accepted")
	}
	if _, err := LoadSession(t.Context(), SessionConfig{WorkingDir: dir, Subagents: []*sdk.Agent{{Name: "custom", Description: "helper", Parameters: agentctx.AgentParameters{Model: connectionTestModel{}}}}}); err == nil {
		t.Fatal("custom compiled subagent accepted")
	}
	direct, err := code.BindModel(t.Context(), code.ModelDefinition{Client: "openai", ID: "compiled"}, testClientSet(t, provider.ConnectionConfig{}, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSession(t.Context(), SessionConfig{WorkingDir: dir, Subagents: []*sdk.Agent{{Name: "direct", Description: "different policy", Parameters: agentctx.AgentParameters{Model: direct}}}}); err == nil {
		t.Fatal("compiled direct model bypassed proxy policy")
	}
	if _, err := LoadSession(t.Context(), SessionConfig{WorkingDir: dir, ResolveModel: func(context.Context, code.ModelDefinition) (model.Model, error) {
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
			if err := os.MkdirAll(filepath.Join(dir, subagentDirectory), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, subagentDirectory, "child.md"), []byte("---\nname: child\ndescription: helper\nsubagents: []\n---\nHelp."), 0600); err != nil {
				t.Fatal(err)
			}
			config := func(variable string) string {
				return "clients: {openai: {provider: openai, connection: {credential: {source: env, variable: " + variable + "}}}}\nmodel: {client: openai, id: fake, input_context_window_tokens: 10000}\nsubagents: [child]\ntools: []\n"
			}
			writeGatewayConfig(t, dir, config("DIRECT_KEY_A"))
			compiledPolicy := provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "COMPILED_KEY_B"}}
			compiledModel, err := code.BindModel(t.Context(), code.ModelDefinition{Client: "openai", ID: "compiled"}, testClientSet(t, compiledPolicy, ""))
			if err != nil {
				t.Fatal(err)
			}
			compiled := &sdk.Agent{Name: "compiled", Description: "application-owned", Parameters: agentctx.AgentParameters{Model: compiledModel}}
			cfg := SessionConfig{WorkingDir: dir, Subagents: []*sdk.Agent{compiled}}
			if customRoot {
				cfg.Model = connectionTestModel{}
			}
			loaded, err := LoadSession(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			session, err := sdk.NewSession(t.Context(), loaded.Root, loaded.Config)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close(context.Background())
			writeGatewayConfig(t, dir, config("DIRECT_KEY_B"))
			cfg.Model = connectionTestModel{}
			if _, err := ReloadSession(t.Context(), session, cfg); err == nil {
				t.Fatal("custom root bypassed frozen connection policy")
			}
			if _, err := (refreshCatalogsTool{}).loadSubagents(tool.Context{Context: t.Context(), Files: session.Files()}, loaded.Root, []string{"child"}, nil); err == nil {
				t.Fatal("custom root refresh changed child policy")
			}
			writeGatewayConfig(t, dir, config("DIRECT_KEY_A"))
			op, err := ReloadSession(t.Context(), session, cfg)
			if err != nil {
				t.Fatalf("unchanged connection with application-owned child: %v", err)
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
