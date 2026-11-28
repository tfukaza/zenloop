package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk/model"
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
	s, err := New(t.Context(), testProjectConfig(t, "test-token", fakeModel{}, ""))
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
	if w := request("GET", "/api/v2/sessions", "", "wrong"); w.Code != 401 {
		t.Fatal(w.Code)
	}
	for _, body := range []string{"", `{"unknown":true}`, `{} {}`} {
		if w := request("POST", "/api/v2/sessions", body, "test-token"); w.Code != 400 {
			t.Fatalf("%q: %d", body, w.Code)
		}
	}
	create := func() api.Session {
		w := request("POST", "/api/v2/sessions", "{}", "test-token")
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
	route := "/api/v2/sessions/" + first.ID + "/agents/" + first.RootAgentID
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
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil || w.Code != 200 || len(detail.Messages) != 2 {
		t.Fatalf("messages: %s", w.Body.String())
	}
	w = request("GET", "/api/v2/sessions/"+second.ID+"/agents/"+second.RootAgentID, "", "test-token")
	var other api.AgentDetail
	if err := json.Unmarshal(w.Body.Bytes(), &other); err != nil || len(other.Messages) != 0 {
		t.Fatalf("history leaked: %d %s", w.Code, w.Body)
	}
	if w = request("POST", "/api/v2/sessions/"+second.ID+"/tasks/"+session.Tasks()[0].ID()+"/cancel", "{}", "test-token"); w.Code != 404 {
		t.Fatal(w.Code)
	}
	path := "/api/v2/sessions/" + first.ID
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
			len(got.Messages) != 2 || !reflect.DeepEqual(got.Messages, detail.Messages) ||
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
			got.TaskID != session.Tasks()[0].ID() || got.Input == nil || got.Input.Text != "hello" {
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
func TestShutdownCancelsWorkAndObservers(t *testing.T) {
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
	created := post(t.Context(), "/api/v2/sessions", "{}")
	var session api.Session
	if err := json.Unmarshal(created.Body.Bytes(), &session); err != nil || created.Code != 201 || session.ID == "" {
		t.Fatalf("create: %d %s", created.Code, created.Body)
	}
	client, cancel := context.WithCancel(t.Context())
	defer cancel()
	admitted := post(client, "/api/v2/sessions/"+session.ID+"/agents/"+session.RootAgentID+"/messages", `{"text":"wait"}`)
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
	if err := s.Close(wait); err != nil {
		t.Fatal(err)
	}
	if work.Err() == nil {
		t.Fatal("backend shutdown did not cancel accepted work")
	}
	if response := post(t.Context(), "/api/v2/sessions", "{}"); response.Code != 503 {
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
	req, _ := http.NewRequestWithContext(ctx, "GET", httpServer.URL+"/api/v2/events", nil)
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
	post, _ := http.NewRequestWithContext(ctx, "POST", httpServer.URL+"/api/v2/sessions", strings.NewReader("{}"))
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
	read, err := http.NewRequestWithContext(ctx, "GET", httpServer.URL+"/api/v2/sessions/"+changed.SessionID, nil)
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
