package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/builtin"
)

type snapshotCatalog struct{}

func (snapshotCatalog) Tools() []tool.Tool              { return []tool.Tool{builtin.ViewImage{}} }
func (snapshotCatalog) Descriptions() map[string]string { return nil }

func TestMCPStartupUsesOneSnapshot(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	const endpoint = "https://original.example.test/mcp"
	cfg := testProjectConfig(t, "token", fakeModel{}, "mcp:\n  servers:\n    tracker: {url: "+endpoint+"}\ndefaults:\n  model: {id: fake}\n")
	// Explicitly register spawn_agent by assigning a file-defined child.
	path := filepath.Join(cfg.WorkingDir, ".zenloop", "config.yaml")
	initial, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	initial = []byte(strings.Replace(string(initial), "root:\n", "root:\n  subagents: [reviewer]\n", 1))
	agents := filepath.Join(cfg.WorkingDir, ".zenloop", "agents")
	if err := os.Mkdir(agents, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agents, "reviewer.md"), []byte("---\nname: reviewer\ndescription: Review work\n---\nReview work"), 0600); err != nil {
		t.Fatal(err)
	}
	write := func(data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(initial)
	calls, closes := 0, 0
	cfg.OpenMCP = func(_ context.Context, mcp code.MCPConfig, _ string) (code.MCPCatalog, func() error, error) {
		calls++
		if mcp.Servers["tracker"].URL != endpoint {
			t.Fatalf("connector received unexpected servers: %+v", mcp.Servers)
		}
		write([]byte(strings.Replace(string(initial), endpoint, "https://edited.example.test/mcp", 1)))
		return snapshotCatalog{}, func() error { closes++; return nil }, nil
	}
	s, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	root, cleanup, err := s.openSession(nil)
	if err != nil {
		t.Fatal(err)
	}
	checkCatalog := func(agent *sdk.Session) {
		t.Helper()
		if !slices.ContainsFunc(agent.Definition().DeferredTools, func(t tool.Tool) bool {
			return t.Definition().Name == "view_image"
		}) {
			t.Fatal("connected tool missing from agent definition")
		}
	}
	checkCatalog(root)
	children, err := root.Spawn(sdk.SpawnRequest{Name: "reviewer"})
	if err != nil {
		t.Fatal(err)
	}
	checkCatalog(children[0])
	reload, err := root.Reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reload.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	saved, err := s.store.Get(root.ID())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved.Recipe), endpoint) || strings.Contains(string(saved.Recipe), "edited.example.test") {
		t.Fatalf("saved wrong binding: %s", saved.Recipe)
	}
	write(initial)
	restored, cleanup, err := s.openSession(&saved)
	if err != nil {
		t.Fatal(err)
	}
	checkCatalog(restored)
	child, ok := restored.Agent(children[0].ID())
	if !ok {
		t.Fatal("restored child missing")
	}
	checkCatalog(child)
	if err := restored.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || closes != 2 {
		t.Fatalf("connector calls=%d closes=%d", calls, closes)
	}
}

func TestWorkerForkRestoresRootRecipeAndHistory(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	s, err := New(t.Context(), testProjectConfig(t, "token", fakeModel{}, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	request := func(path, body string, status int) []byte {
		t.Helper()
		req := httptest.NewRequest("POST", api.Prefix+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer token")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return rec.Body.Bytes()
	}
	var initial api.Session
	if err := json.Unmarshal(request("/sessions", "{}", 201), &initial); err != nil {
		t.Fatal(err)
	}
	path := "/sessions/" + initial.ID
	root := s.sessions[initial.ID].session
	request(path+"/agents/"+initial.RootAgentID+"/start", `{"text":"before forking"}`, 202)
	if err := root.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	var fork api.Agent
	if err := json.Unmarshal(request(path+"/agents/"+initial.RootAgentID+"/fork", "{}", 201), &fork); err != nil {
		t.Fatal(err)
	}
	originalChild, ok := root.Agent(fork.ID)
	if !ok || originalChild.History().Len() != 2 || fork.ParentID != root.ID() {
		t.Fatalf("unexpected fork: %+v", fork)
	}
	project := filepath.Join(s.cfg.WorkingDir, ".zenloop", "config.yaml")
	data, err := os.ReadFile(project)
	if err != nil {
		t.Fatal(err)
	}
	newConfig := strings.Replace(string(data), "root:\n", "root:\n  system_prompt: Parent only\n", 1)
	if err := os.WriteFile(project, []byte(newConfig), 0600); err != nil {
		t.Fatal(err)
	}
	reload, err := root.Reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reload.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	request(path+"/close", "{}", 200)
	request(path+"/restore", "{}", 200)
	restored := s.sessions[initial.ID].session
	child, ok := restored.Agent(fork.ID)
	if !ok || child.History().Len() != 2 || child.History().At(0).Text() != "before forking" ||
		!child.History().At(1).Replay().Equal(restored.History().At(1).Replay()) {
		t.Fatal("restored fork lost history, replay, or identity")
	}
	if child.Parameters().SystemPrompt == restored.Parameters().SystemPrompt {
		t.Fatal("restored branch inherited the updated parent recipe")
	}
	if len(child.Tasks()) != 0 {
		t.Fatal("restored fork started without an assignment")
	}
}

func TestWorkerHibernatedAgentHistoryAndWake(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s, err := New(ctx, testProjectConfig(t, "token", fakeModel{}, "session:\n  idle_hibernate_after: 20ms\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	root, cleanup, err := s.openSession(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.host(root, cleanup, ""); err != nil {
		t.Fatal(err)
	}
	sub, err := root.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if err := root.Start("first assignment"); err != nil {
		t.Fatal(err)
	}
	for !root.Snapshot().Hibernated {
		select {
		case <-sub.Changed:
		case <-ctx.Done():
			t.Fatal("agent did not hibernate")
		}
	}
	inbox := root.Inbox()
	req := httptest.NewRequest("GET", api.Prefix+"/sessions/"+root.ID()+"/agents/"+root.ID(), nil)
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	var detail api.AgentDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil || rec.Code != 200 ||
		detail.Agent.Residency != "hibernated" || len(detail.Messages) != 2 ||
		!root.Snapshot().Hibernated || inbox == "" || inbox != root.Inbox() {
		t.Fatalf("cold inspection: %d %s, %v", rec.Code, rec.Body, err)
	}
	task, err := root.StartInputTask(sdk.UserMessage{Text: "wake assignment"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	window, err := root.ReadContextWindow(ctx)
	if err != nil || window.Len() != 4 || window.At(0).Message.Text() != "first assignment" ||
		window.At(2).Message.Text() != "wake assignment" || root.Inbox() != inbox {
		t.Fatalf("wake lost conversation or address: %v", err)
	}
}
