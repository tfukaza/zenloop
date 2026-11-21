package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
)

type fakeModel struct{}

func (fakeModel) ModelID() string { return "fake" }
func (fakeModel) Generate(ctx context.Context, r model.Request) (model.Response, error) {
	return model.Response{Message: model.NewMessage(model.MessageInput{Role: model.Assistant, Text: "summary", Replay: model.NewReplay("private-provider", "private-model", "private-endpoint", []model.JSON{model.NewJSON([]byte(`{"secret":"replay-sentinel"}`))})}), StopReason: model.Complete}, nil
}
func TestSessionsAndStrictBoundary(t *testing.T) {
	s, err := New(t.Context(), Config{Token: "test-token", NewSession: func(ctx context.Context, broker messaging.Broker) (*sdk.Session, error) {
		return sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: fakeModel{}}}, sdk.SessionConfig{WorkingDir: t.TempDir(), Messaging: broker})
	}})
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
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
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
	json.Unmarshal(w.Body.Bytes(), &detail)
	if len(detail.Messages) != 2 {
		t.Fatalf("messages: %s", w.Body.String())
	}
	w = request("GET", "/api/v1/sessions/"+second.ID+"/agents/"+second.RootAgentID, "", "test-token")
	json.Unmarshal(w.Body.Bytes(), &detail)
	if len(detail.Messages) != 0 {
		t.Fatal("history leaked")
	}
	if w = request("POST", "/api/v1/sessions/"+second.ID+"/tasks/"+session.Tasks()[0].ID()+"/cancel", "{}", "test-token"); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w = request("POST", "/api/v1/sessions/"+first.ID+"/close", "{}", "test-token"); w.Code != 202 {
		t.Fatal(w.Code)
	}
	if w = request("GET", route, "", "test-token"); w.Code != 200 {
		t.Fatal(w.Code)
	}
}

type gatedModel struct{ entered chan struct{} }

func (g gatedModel) ModelID() string { return "gated" }
func (g gatedModel) Generate(ctx context.Context, _ model.Request) (model.Response, error) {
	select {
	case g.entered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return model.Response{}, ctx.Err()
}
func TestShutdownCancelsWorkAndObservers(t *testing.T) {
	entered := make(chan struct{}, 1)
	s, err := New(t.Context(), Config{Token: "token", NewSession: func(ctx context.Context, broker messaging.Broker) (*sdk.Session, error) {
		return sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: gatedModel{entered}}}, sdk.SessionConfig{Messaging: broker})
	}})
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	post := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	created := post("/api/v1/sessions", "{}")
	var session api.Session
	json.Unmarshal(created.Body.Bytes(), &session)
	admitted := post("/api/v1/sessions/"+session.ID+"/agents/"+session.RootAgentID+"/messages", `{"text":"wait"}`)
	if admitted.Code != 202 {
		t.Fatal(admitted.Code)
	}
	select {
	case <-entered:
	case <-t.Context().Done():
		t.Fatal("model not entered")
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if response := post("/api/v1/sessions", "{}"); response.Code != 503 {
		t.Fatal(response.Code)
	}
}

func TestEventStreamCommittedSessionPublication(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s, err := New(ctx, Config{Token: "token", NewSession: func(ctx context.Context, broker messaging.Broker) (*sdk.Session, error) {
		return sdk.NewSession(ctx, &sdk.Agent{Parameters: agentctx.AgentParameters{Model: fakeModel{}}}, sdk.SessionConfig{Messaging: broker})
	}})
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
	created, err := http.DefaultClient.Do(post)
	if err != nil {
		t.Fatal(err)
	}
	created.Body.Close()
	if !scanner.Scan() || scanner.Text() != "event: changed" {
		t.Fatalf("missing committed invalidation: %v", scanner.Err())
	}
}
