package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func TestProjectMessaging(t *testing.T) {
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	newBackend := func() *Server {
		t.Helper()
		cfg := testProjectConfig(t, "test", fakeModel{}, "session:\n  delivery: {disable_idle_wakeup: true}\n")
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
		request(s, http.MethodPost, "/api/v2/sessions", 201, &v)
		return s.sessions[v.ID].session
	}
	s := newBackend()
	a, b := create(s), create(s)
	var agents []api.ProjectAgent
	request(s, http.MethodGet, "/api/v2/agents", 200, &agents)
	if len(agents) != 2 || agents[0].Inbox == "" || agents[1].Inbox == "" {
		t.Fatalf("directory = %+v", agents)
	}
	out := messaging.Outgoing{Body: "hello"}
	receipt, err := a.Publish(t.Context(), b.Inbox(), out)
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
	if _, err := other.Publish(t.Context(), b.Inbox(), out); !errors.Is(err, messaging.ErrUnknownQueue) {
		t.Fatalf("cross-backend publish: %v", err)
	}
	inbox := a.Inbox()
	path := "/api/v2/sessions/" + a.ID()
	var closed map[string]bool
	request(s, http.MethodPost, path+"/close", 200, &closed)
	if !closed["closed"] {
		t.Fatal("session was not closed")
	}
	if _, err := b.Publish(t.Context(), inbox, out); !errors.Is(err, messaging.ErrUnknownQueue) {
		t.Fatalf("closed recipient publish: %v", err)
	}
	c := create(s)
	if _, err := b.Publish(t.Context(), c.Inbox(), out); err != nil {
		t.Fatal(err)
	}
	request(s, http.MethodGet, "/api/v2/agents", 200, &agents)
	if len(agents) != 2 || agents[0].ID == a.ID() || agents[1].ID == a.ID() {
		t.Fatalf("directory after close = %+v", agents)
	}
	var restored api.Session
	request(s, http.MethodPost, path+"/restore", 200, &restored)
	if restored.ID != a.ID() || restored.RootAgentID != a.ID() {
		t.Fatalf("restored identity = %+v", restored)
	}
	request(s, http.MethodGet, "/api/v2/agents", 200, &agents)
	var restoredInbox messaging.QueueID
	for _, agent := range agents {
		if agent.ID == a.ID() {
			restoredInbox = messaging.QueueID(agent.Inbox)
		}
	}
	if restoredInbox == "" || restoredInbox == inbox {
		t.Fatalf("restored inbox = %q, prior = %q", restoredInbox, inbox)
	}
	if _, err := b.Publish(t.Context(), inbox, out); !errors.Is(err, messaging.ErrUnknownQueue) {
		t.Fatalf("old inbox became reachable after restore: %v", err)
	}
	if _, err := b.Publish(t.Context(), restoredInbox, out); err != nil {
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
	config := "root:\n  model: {client: openai, id: fixture}\n  tools: [list_agents, publish]\n"
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), Config{Token: "test", WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/api/v2/sessions", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer test")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create with messaging tools: %d %s", w.Code, w.Body)
	}
	agents := s.agents()
	if len(agents) != 1 || agents[0].Inbox == "" {
		t.Fatalf("directory = %+v", agents)
	}
}
