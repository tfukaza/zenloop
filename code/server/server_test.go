package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/client"
	codeyaml "github.com/tfukaza/zenloop/code/yaml"
	"github.com/tfukaza/zenloop/sdk"
	mcpcatalog "github.com/tfukaza/zenloop/sdk/mcp/catalog"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
)

type fakeModel struct{}

func (fakeModel) ModelID() string { return "fake" }
func (fakeModel) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "summary", Replay: model.NewReplay("private-provider", "private-model", "private-endpoint", []model.JSON{model.NewJSON([]byte(`{"secret":"replay-sentinel"}`))})}), StopReason: model.Complete}, nil
}
func testProjectConfig(t *testing.T, token string, fixture model.Model, declarations string) Config {
	t.Helper()
	project := t.TempDir()
	dir := filepath.Join(project, ".zenloop")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root := "root:\n  model: {id: " + fixture.ModelID() + "}\n  compaction: {enabled: false}\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(root+declarations), 0600); err != nil {
		t.Fatal(err)
	}
	return Config{Token: token, WorkingDir: project, ResolveModel: func(_ context.Context, definition code.ModelDefinition) (model.Model, error) {
		if definition.ID != fixture.ModelID() {
			t.Errorf("bound model %q, want %q", definition.ID, fixture.ModelID())
		}
		return fixture, nil
	}}
}
func TestSessionsAndStrictBoundary(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	s, err := New(t.Context(), testProjectConfig(t, "test-token", fakeModel{}, "  system_prompt_sections: [identity]\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	request := func(method, path, body, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if w := request("GET", "/api/v2/sessions", "", "test-token"); w.Code != http.StatusNotFound {
		t.Fatalf("superseded worker route returned %d", w.Code)
	}
	if w := request("GET", "/api/v1/sessions", "", "wrong"); w.Code != 401 {
		t.Fatal(w.Code)
	}
	for _, body := range []string{"", `{"unknown":true}`, `{} {}`} {
		if w := request("POST", "/api/v1/sessions", body, "test-token"); w.Code != 400 {
			t.Fatalf("%q: %d", body, w.Code)
		}
	}
	create := func() api.Session {
		w := request("POST", "/api/v1/sessions", "{}", "test-token")
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body.String())
		}
		var v api.Session
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	first, second := create(), create()
	if first.ID == second.ID || first.RootAgentID == second.RootAgentID {
		t.Fatal("shared identities")
	}
	route := "/api/v1/sessions/" + first.ID + "/agents/" + first.RootAgentID
	if w := request("POST", route+"/messages", `{"text":"hello","urgency":"invalid"}`, "test-token"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	w := request("POST", route+"/messages", `{"text":"hello"}`, "test-token")
	var receipt api.Receipt
	if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil || w.Code != 202 || receipt.OperationID == "" {
		t.Fatalf("message admission: %d %s", w.Code, w.Body)
	}
	s.mu.Lock()
	session := s.sessions[first.ID].session
	s.mu.Unlock()
	if err := session.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	w = request("GET", route, "", "test-token")
	if strings.Contains(w.Body.String(), "replay-sentinel") || strings.Contains(w.Body.String(), "private-endpoint") {
		t.Fatal("native replay leaked")
	}
	var detail api.AgentDetail
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil || w.Code != 200 || len(detail.Messages) != 3 {
		t.Fatalf("messages: %s", w.Body.String())
	}
	identity := detail.Messages[1]
	if identity.Kind != sdk.RuntimeBaselineKind || identity.Runtime.Key != "identity/self" || identity.Runtime.Revision == 0 ||
		identity.Runtime.Removed || strings.Count(w.Body.String(), `"runtime":`) != 1 {
		t.Fatalf("runtime metadata: %s", w.Body.String())
	}
	w = request("GET", "/api/v1/sessions/"+second.ID+"/agents/"+second.RootAgentID, "", "test-token")
	var other api.AgentDetail
	if err := json.Unmarshal(w.Body.Bytes(), &other); err != nil || len(other.Messages) != 0 {
		t.Fatalf("history leaked: %d %s", w.Code, w.Body)
	}
	if w = request("POST", "/api/v1/sessions/"+second.ID+"/agents/"+session.ID()+"/stop", "{}", "test-token"); w.Code != 404 {
		t.Fatal(w.Code)
	}
	path := "/api/v1/sessions/" + first.ID
	if w = request("POST", path+"/close", "{}", "test-token"); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	readSession := func(w *httptest.ResponseRecorder, wantResidency string) {
		t.Helper()
		var got api.Session
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 ||
			got.Residency != wantResidency || got.ID != first.ID || got.RootAgentID != first.RootAgentID {
			t.Fatalf("session state: %d %s", w.Code, w.Body)
		}
	}
	readHistory := func() {
		t.Helper()
		w := request("GET", route, "", "test-token")
		var got api.AgentDetail
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 ||
			!reflect.DeepEqual(got.Messages, detail.Messages) ||
			strings.Contains(w.Body.String(), "replay-sentinel") || strings.Contains(w.Body.String(), "private-endpoint") {
			t.Fatalf("retained history: %d %s", w.Code, w.Body)
		}
	}
	readReceipt := func() {
		t.Helper()
		w := request("GET", path+"/operations/"+receipt.OperationID, "", "test-token")
		var got api.Receipt
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 ||
			got.OperationID != receipt.OperationID || got.Status != "applied" ||
			got.Input == nil || got.Input.Text != "hello" {
			t.Fatalf("retained receipt: %d %s", w.Code, w.Body)
		}
	}
	readSession(request("GET", path, "", "test-token"), "saved")
	readHistory()
	readReceipt()
	readSession(request("POST", path+"/restore", "{}", "test-token"), "loaded")
	readHistory()
	readReceipt()
}

type gatedModel struct{ entered chan context.Context }

func (g gatedModel) ModelID() string { return "gated" }
func (g gatedModel) Generate(ctx context.Context, _ model.Request) (model.Response, error) {
	select {
	case g.entered <- ctx:
	default:
	}
	<-ctx.Done()
	return model.Response{}, ctx.Err()
}
func TestStopAndShutdownCancelOwnedWork(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	entered := make(chan context.Context, 1)
	s, err := New(t.Context(), testProjectConfig(t, "token", gatedModel{entered}, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	handler := s.Handler()
	post := func(ctx context.Context, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, "POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	created := post(t.Context(), "/api/v1/sessions", "{}")
	var session api.Session
	if err := json.Unmarshal(created.Body.Bytes(), &session); err != nil || created.Code != 201 || session.ID == "" {
		t.Fatalf("create: %d %s", created.Code, created.Body)
	}
	client, cancel := context.WithCancel(t.Context())
	defer cancel()
	route := "/api/v1/sessions/" + session.ID + "/agents/" + session.RootAgentID
	admitted := post(client, route+"/messages", `{"text":"wait"}`)
	if admitted.Code != 202 {
		t.Fatalf("admission: %d %s", admitted.Code, admitted.Body)
	}
	var work context.Context
	wait, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	select {
	case work = <-entered:
	case <-wait.Done():
		t.Fatal("model not entered")
	}
	cancel()
	if err := work.Err(); err != nil {
		t.Fatalf("client cancellation ended accepted work: %v", err)
	}
	if response := post(wait, route+"/stop", "{}"); response.Code != 202 {
		t.Fatalf("stop: %d %s", response.Code, response.Body)
	}
	s.mu.Lock()
	live := s.sessions[session.ID].session
	s.mu.Unlock()
	if _, err := live.Wait(wait); !errors.Is(err, context.Canceled) || live.Snapshot().State != sdk.AgentStopped {
		t.Fatalf("stop: %v status=%s", err, live.Snapshot().State)
	}
	if response := post(wait, route+"/start", `{"text":"resume"}`); response.Code != 202 {
		t.Fatalf("resume: %d %s", response.Code, response.Body)
	}
	select {
	case work = <-entered:
	case <-wait.Done():
		t.Fatal("model did not resume")
	}
	if err := s.Close(wait); err != nil {
		t.Fatal(err)
	}
	if work.Err() == nil {
		t.Fatal("backend shutdown did not cancel accepted work")
	}
	if response := post(t.Context(), "/api/v1/sessions", "{}"); response.Code != 503 {
		t.Fatal(response.Code)
	}
}

func TestEventStreamCommittedSessionPublication(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	s, err := New(ctx, testProjectConfig(t, "token", fakeModel{}, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	httpServer := httptest.NewServer(s.Handler())
	defer httpServer.Close()
	req, _ := http.NewRequestWithContext(ctx, "GET", httpServer.URL+"/api/v1/events", nil)
	req.Header.Set("Authorization", "Bearer token")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	scanner := bufio.NewScanner(response.Body)
	if !scanner.Scan() || scanner.Text() != "event: ready" {
		t.Fatal("missing ready event")
	}
	scanner.Scan()
	scanner.Scan()
	post, _ := http.NewRequestWithContext(ctx, "POST", httpServer.URL+"/api/v1/sessions", strings.NewReader("{}"))
	post.Header.Set("Authorization", "Bearer token")
	type creation struct {
		session api.Session
		status  int
		err     error
	}
	created := make(chan creation, 1)
	go func() {
		result, err := http.DefaultClient.Do(post)
		if err != nil {
			created <- creation{err: err}
			return
		}
		defer result.Body.Close()
		item := creation{status: result.StatusCode}
		item.err = json.NewDecoder(result.Body).Decode(&item.session)
		created <- item
	}()
	if !scanner.Scan() || scanner.Text() != "event: changed" || !scanner.Scan() {
		t.Fatalf("missing committed invalidation: %v", scanner.Err())
	}
	var changed api.Changed
	payload, ok := strings.CutPrefix(scanner.Text(), "data: ")
	if err := json.Unmarshal([]byte(payload), &changed); err != nil || !ok || changed.SessionID == "" {
		t.Fatalf("invalidated session: %q", scanner.Text())
	}
	read, err := http.NewRequestWithContext(ctx, "GET", httpServer.URL+"/api/v1/sessions/"+changed.SessionID, nil)
	if err != nil {
		t.Fatal(err)
	}
	read.Header.Set("Authorization", "Bearer token")
	state, err := http.DefaultClient.Do(read)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Body.Close()
	var committed api.Session
	if err := json.NewDecoder(state.Body).Decode(&committed); err != nil ||
		state.StatusCode != 200 || committed.ID != changed.SessionID || committed.Residency != "loaded" {
		t.Fatalf("invalidation did not refer to a readable session: %+v, %v", committed, err)
	}
	result := <-created
	if result.err != nil || result.status != 201 || result.session.ID != changed.SessionID {
		t.Fatalf("unexpected create response: %+v, want %s", result, changed.SessionID)
	}
}

func TestProjectMessaging(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	newBackend := func() *Server {
		t.Helper()
		cfg := testProjectConfig(t, "test", fakeModel{}, "session:\n  work_queue: {disable_idle_wakeup: true}\n")
		s, err := New(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := s.Close(context.Background()); err != nil {
				t.Error(err)
			}
		})
		return s
	}
	request := func(s *Server, method, path string, status int, out any) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer test")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	create := func(s *Server) *sdk.Session {
		t.Helper()
		var v api.Session
		request(s, http.MethodPost, "/api/v1/sessions", 201, &v)
		return s.sessions[v.ID].session
	}
	s := newBackend()
	a, b := create(s), create(s)
	var agents []api.ProjectAgent
	request(s, http.MethodGet, "/api/v1/agents", 200, &agents)
	if len(agents) != 2 || agents[0].ID == agents[1].ID {
		t.Fatalf("directory = %+v", agents)
	}
	out := messaging.Outgoing{Body: "hello"}
	receipt, err := a.Send(t.Context(), b.ID(), out)
	if err != nil || receipt.Recipients != 1 {
		t.Fatalf("receipt = %+v, %v", receipt, err)
	}
	for range 2 {
		messages, err := b.PeekMessages(t.Context(), messaging.ReadOptions{MaxMessages: 2, MaxBytes: 100})
		if err != nil || len(messages) != 1 || messages[0].From != a.ID() || messages[0].Body != out.Body {
			t.Fatalf("peek = %+v, %v", messages, err)
		}
	}
	other := create(newBackend())
	if _, err := other.Send(t.Context(), b.ID(), out); !errors.Is(err, messaging.ErrUnregistered) {
		t.Fatalf("cross-backend publish: %v", err)
	}
	inbox := a.Inbox()
	path := "/api/v1/sessions/" + a.ID()
	var closed map[string]bool
	request(s, http.MethodPost, path+"/close", 200, &closed)
	if !closed["closed"] {
		t.Fatal("session was not closed")
	}
	if _, err := b.Send(t.Context(), a.ID(), out); !errors.Is(err, messaging.ErrUnregistered) {
		t.Fatalf("closed recipient publish: %v", err)
	}
	c := create(s)
	if _, err := b.Send(t.Context(), c.ID(), out); err != nil {
		t.Fatal(err)
	}
	request(s, http.MethodGet, "/api/v1/agents", 200, &agents)
	if len(agents) != 2 || agents[0].ID == a.ID() || agents[1].ID == a.ID() {
		t.Fatalf("directory after close = %+v", agents)
	}
	var restored api.Session
	request(s, http.MethodPost, path+"/restore", 200, &restored)
	if restored.ID != a.ID() || restored.RootAgentID != a.ID() {
		t.Fatalf("restored identity = %+v", restored)
	}
	request(s, http.MethodGet, "/api/v1/agents", 200, &agents)
	restoredInbox := s.sessions[restored.ID].session.Inbox()
	if len(agents) != 3 {
		t.Fatalf("directory after restore = %+v", agents)
	}
	if restoredInbox == "" || restoredInbox == inbox {
		t.Fatalf("restored inbox = %q, prior = %q", restoredInbox, inbox)
	}
	if _, err := b.Publish(t.Context(), inbox, out); !errors.Is(err, messaging.ErrUnknownChannel) {
		t.Fatalf("old inbox became reachable after restore: %v", err)
	}
	if _, err := b.Send(t.Context(), restored.RootAgentID, out); err != nil {
		t.Fatalf("restored inbox is unreachable: %v", err)
	}
}

func TestDefaultHostedMessagingCatalog(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	dir := t.TempDir()
	configDir := filepath.Join(dir, ".zenloop")
	if err := os.Mkdir(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	config := "root:\n  model: {client: openai, id: fixture}\n  tools: [list_agents, send_dm, list_channels, delete_channel]\n"
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), Config{Token: "test", WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer test")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create with messaging tools: %d %s", w.Code, w.Body)
	}
	agents := s.agents()
	if len(agents) != 1 || agents[0].ID == "" {
		t.Fatalf("directory = %+v", agents)
	}
	for _, candidate := range s.sessionConfig().Tools {
		switch name := candidate.Definition().Name; name {
		case "list_queues", "delete_queue":
			t.Errorf("hosted catalog still advertises %q", name)
		}
	}
}

type snapshotCatalog struct{}

type snapshotTool struct{ filetools.ViewImage }

func (snapshotTool) Source() string { return "tracker" }
func (t snapshotTool) Definition() tool.Definition {
	d := t.ViewImage.Definition()
	d.Name = "tracker_fixture"
	return d
}
func (snapshotCatalog) Server(name string) (mcpcatalog.Server, bool) {
	return mcpcatalog.Server{Name: "tracker", Description: "Tracker", Tools: []mcpcatalog.Tool{{Name: "fixture", Tool: snapshotTool{}}}}, name == "tracker"
}

func TestMCPStartupUsesOneSnapshot(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	const endpoint = "https://original.example.test/mcp"
	cfg := testProjectConfig(t, "token", fakeModel{}, "mcp:\n  servers:\n    tracker: {url: "+endpoint+"}\ndefaults:\n  model: {id: fake}\n  mcp_servers: [{name: tracker, exposure: direct}]\n")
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
		servers := agent.Definition().MCPServers
		if len(servers) != 1 || servers[0].Name != "tracker" || len(servers[0].Tools) != 1 ||
			servers[0].Tools[0].Tool.Definition().Name != "tracker_fixture" {
			t.Fatal("connected tool missing from agent attachment")
		}
	}
	checkCatalog(root)
	children, err := root.PrepareChildren(sdk.SpawnRequest{Name: "reviewer"})
	if err != nil {
		t.Fatal(err)
	}
	checkCatalog(children[0])
	reload, err := root.Reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := reload.Wait(t.Context()); err != nil {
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
	newConfig := strings.Replace(string(data), "root:\n", "root:\n  system_prompt: Parent only\n  resume_on_child_reply: false\n", 1)
	if err := os.WriteFile(project, []byte(newConfig), 0600); err != nil {
		t.Fatal(err)
	}
	reload, err := root.Reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := reload.Wait(t.Context()); err != nil {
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
	if !*child.Parameters().ResumeOnChildReply || *restored.Parameters().ResumeOnChildReply {
		t.Fatal("restore lost the fork's original reply policy or the parent's reloaded policy")
	}
	if child.Snapshot().State != sdk.AgentUnassigned {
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
	err = root.StartInput(sdk.UserMessage{Text: "wake assignment"})
	task := root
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

type settingsModel struct {
	id       string
	generate func(context.Context, model.Request) (model.Response, error)
}

func (m settingsModel) ModelID() string             { return m.id }
func (m settingsModel) ImageInputFormats() []string { return []string{"image/png"} }
func (m settingsModel) Generate(ctx context.Context, req model.Request) (model.Response, error) {
	return m.generate(ctx, req)
}

func TestCommittedSettingsAndReload(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	t.Setenv("ZLC_SETTINGS_TEST_KEY", "key-value-sentinel")

	cfg := testProjectConfig(t, "token", fakeModel{}, "")
	path := filepath.Join(cfg.WorkingDir, ".zenloop", "config.yaml")
	writeConfig := func(modelID string, images bool, calls int, hibernate string, pending int) {
		t.Helper()
		source := fmt.Sprintf(`session:
  idle_hibernate_after: %s
  queue_limits: {max_pending: %d}
  clients:
    fixture: {provider: openai, connection: {credential: {source: env, variable: ZLC_SETTINGS_TEST_KEY}}}
mcp:
  servers:
    fixture:
      url: https://example.test/mcp
      headers: {Authorization: mcp-header-sentinel}
root:
  model: {client: fixture, id: %s}
  images: %t
  limits: {max_model_calls: %d, tool_timeout: 3s}
  system_prompt: prompt-content-sentinel
  compaction: {enabled: false}
`, hibernate, pending, modelID, images, calls)
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig("initial", false, 2, "150ms", 17)
	var bindingCalls, mcpCalls, modelCalls atomic.Int32
	entered, finish := make(chan struct{}), make(chan struct{})
	var release sync.Once
	releaseModel := func() { release.Do(func() { close(finish) }) }
	cfg.ResolveModel = func(_ context.Context, config code.ModelDefinition) (model.Model, error) {
		bindingCalls.Add(1)
		return settingsModel{id: config.ID, generate: func(ctx context.Context, _ model.Request) (model.Response, error) {
			switch call := modelCalls.Add(1); {
			case call == 1 && config.ID == "initial":
				close(entered)
				select {
				case <-ctx.Done():
					return model.Response{}, ctx.Err()
				case <-finish:
				}
			case call == 2 && config.ID == "updated":
			default:
				t.Errorf("unexpected model invocation %d with %q", call, config.ID)
				return model.Response{}, errors.New("unexpected model invocation")
			}
			return model.Response{StopReason: model.Complete, Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "done"})}, nil
		}}, nil
	}
	cfg.OpenMCP = func(context.Context, code.MCPConfig, string) (code.MCPCatalog, func() error, error) {
		mcpCalls.Add(1)
		return snapshotCatalog{}, nil, nil
	}
	s, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	handler := s.Handler()
	checkPrivacy := func(raw []byte) {
		t.Helper()
		for _, sentinel := range []string{"key-value-sentinel", "mcp-header-sentinel", "prompt-content-sentinel"} {
			if strings.Contains(string(raw), sentinel) {
				t.Errorf("settings exposed %q", sentinel)
			}
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/settings") {
			captured := httptest.NewRecorder()
			handler.ServeHTTP(captured, r)
			checkPrivacy(captured.Body.Bytes())
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(captured.Code)
			_, _ = io.Copy(w, captured.Body)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer func() {
		releaseModel()
		server.Close()
	}()
	c, err := client.New(api.Ready{URL: server.URL, Version: api.Version}, cfg.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	unauthenticated := httptest.NewRecorder()
	handler.ServeHTTP(unauthenticated, httptest.NewRequest("GET", api.Prefix+"/settings", nil))
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("settings requires authorization: %d", unauthenticated.Code)
	}
	project, err := c.ProjectSettings(ctx)
	if err != nil || project.IdleHibernateAfter != "150ms" || project.MaxPendingOperations != 17 || len(project.Models) != 1 || project.Models[0].Model != "initial" || len(project.Credentials) != 1 || project.Credentials[0].State != "set" {
		t.Fatalf("project settings: %+v, %v", project, err)
	}
	if bindingCalls.Load() != 0 || mcpCalls.Load() != 0 {
		t.Fatal("project inspection bound agents or MCP")
	}

	session, err := c.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	read := func(wantModel string, wantImages bool, wantCalls int) {
		t.Helper()
		v, err := c.AgentSettings(ctx, session.ID, session.RootAgentID)
		if err != nil || v.Model != wantModel || v.Images != wantImages || v.MaxModelCalls != wantCalls || v.ToolTimeout != "3s" {
			t.Fatalf("agent settings: %+v, %v", v, err)
		}
	}
	read("initial", false, 2)
	if bindingCalls.Load() != 1 || mcpCalls.Load() != 1 {
		t.Fatal("agent inspection rebound clients")
	}
	started, err := c.Start(ctx, session.ID, session.RootAgentID, api.MessageInput{Text: "first"})
	if err != nil || started.AgentID == "" {
		t.Fatalf("start: %+v, %v", started, err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	writeConfig("updated", true, 4, "9s", 99)
	pending := make(chan error, 1)
	go func() {
		_, err := c.ReloadSettings(ctx, session.ID, session.RootAgentID)
		pending <- err
	}()
	read("initial", false, 2)
	select {
	case err := <-pending:
		t.Fatalf("reload returned before active assignment finished: %v", err)
	default:
	}
	releaseModel()
	select {
	case err := <-pending:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	read("updated", true, 4)
	writeConfig("invalid", false, -1, "9s", 99)
	if _, err := c.ReloadSettings(ctx, session.ID, session.RootAgentID); !isSettingsStatus(err, http.StatusUnprocessableEntity) {
		t.Fatalf("invalid reload: %v", err)
	}
	read("updated", true, 4)

	agentResidency := func() string {
		t.Helper()
		v, err := c.Session(ctx, session.ID)
		if err != nil || len(v.Agents) != 1 {
			t.Fatalf("session inspection: %+v %v", v, err)
		}
		return v.Agents[0].Residency
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for agentResidency() != "hibernated" {
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	read("updated", true, 4)
	if agentResidency() != "hibernated" {
		t.Fatal("inspection hydrated agent")
	}
	if err := c.CloseSession(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	saved, err := s.store.Get(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	setup, _, cleanup, err := codeyaml.OpenSession(ctx, codeyaml.SessionConfig{
		WorkingDir: cfg.WorkingDir, ResolveModel: cfg.ResolveModel,
	}, codeyaml.OpenOptions{Recipe: saved.Recipe, OpenMCP: cfg.OpenMCP})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if setup.Config.Hibernation.IdleTimeout != 150*time.Millisecond || setup.Config.QueueLimits.MaxPending != 17 {
		t.Fatalf("reload changed restored construction-time settings: %+v", setup.Config)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	read("updated", true, 4)
	if _, err := c.ReloadSettings(ctx, session.ID, session.RootAgentID); !isSettingsStatus(err, http.StatusConflict) {
		t.Fatalf("saved reload: %v", err)
	}
	if modelCalls.Load() < 1 || modelCalls.Load() > 2 || bindingCalls.Load() != 3 || mcpCalls.Load() != 2 {
		t.Fatalf("unexpected execution: model=%d binding=%d MCP=%d", modelCalls.Load(), bindingCalls.Load(), mcpCalls.Load())
	}
}

func isSettingsStatus(err error, status int) bool {
	var response *client.Error
	return errors.As(err, &response) && response.Status == status
}
