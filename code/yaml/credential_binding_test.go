package yaml

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/internal/testfixture"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"

	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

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
	if err := os.MkdirAll(filepath.Join(dir, ".agent/subagent"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".agent/subagent/child.md"), []byte("---\nname: child\ndescription: helper\nsubagents: []\n---\nHelp."), 0600); err != nil {
		t.Fatal(err)
	}
	writeConfig := func(variable string) {
		t.Helper()
		text := fmt.Sprintf("clients: {openai: {provider: openai, base_url: %q, connection: {credential: {source: env, variable: %s}}}}\nmodel: {client: openai, id: fake}\nsubagents: [child]\n", server.URL, variable)
		if err := os.WriteFile(filepath.Join(dir, rootConfigPath), []byte(testfixture.RootYAML(text)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig("PROJECT_KEY_A")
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
	writeConfig("PROJECT_KEY_B")
	fresh, err := LoadSession(t.Context(), SessionConfig{WorkingDir: dir})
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
	refreshed, err := (refreshCatalogsTool{}).loadSubagents(tool.Context{Context: t.Context(), Files: files}, loaded.Root, []string{"child"}, nil)
	if err == nil {
		t.Fatal("refresh changed retained connection")
	}
	_ = refreshed
	t.Setenv("PROJECT_HOST_KEY", "host")
	override := &provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "PROJECT_HOST_KEY"}}
	host, err := LoadSession(t.Context(), SessionConfig{WorkingDir: dir, Clients: testClientSet(t, *override, server.URL)})
	if err != nil {
		t.Fatal(err)
	}
	generate(host.Root.Parameters.Model)
	generate(host.Root.Subagents[0].Parameters.Model)
	writeConfig("MISSING_ZENLOOP_TEST_KEY")
	t.Setenv("MISSING_ZENLOOP_TEST_KEY", "")
	missing, err := LoadSession(t.Context(), SessionConfig{WorkingDir: dir})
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

func (summaryPrimary) ModelID() string           { return "primary" }
func (summaryPrimary) InputContextWindow() int64 { return 10000 }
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
			if err := os.Mkdir(filepath.Join(dir, ".agent"), 0700); err != nil {
				t.Fatal(err)
			}
			text := "defaults:\n  compaction:\n    model: {client: openai, id: summary}\n    input_window_tokens: 8000\n    summary_input_window_tokens: 10000\nsession:\n  clients: {openai: {provider: openai, connection: {credential: {source: env, variable: PROJECT_SUMMARY_KEY}}}}\n"
			if err := os.WriteFile(filepath.Join(dir, rootConfigPath), []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := SessionConfig{WorkingDir: dir, Model: summaryPrimary{}}
			expected := "Bearer summary-key"
			if host {
				cfg.Clients = testClientSet(t, provider.ConnectionConfig{Credential: credential.Config{Source: credential.Environment, Variable: "PROJECT_SUMMARY_HOST_KEY"}}, server.URL)
				expected = "Bearer host-summary"
			}
			callback, err := LoadCompaction(t.Context(), cfg)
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
