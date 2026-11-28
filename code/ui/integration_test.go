package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tfukaza/zenloop/code/api"
)

// Exercise actual worker startup, YAML/provider binding, and browser API routing.
func TestActualWorkerSessionIsolation(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess integration")
	}
	t.Setenv("ZENLOOP_STATE_DIR", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	binary := filepath.Join(t.TempDir(), "zlc")
	build := exec.CommandContext(ctx, "go", "build", "-tags", "zenloop_anthropic", "-o", binary, "../cmd/zlc")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build worker: %v\n%s", err, out)
	}
	var mu sync.Mutex
	var inputs []string
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		raw, _ := json.Marshal(body.Messages)
		mu.Lock()
		inputs = append(inputs, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"fixture","type":"message","role":"assistant","model":"fixture","content":[{"type":"text","text":"fixture summary"}],"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":2}}`)
	}))
	defer fixture.Close()
	projectDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(projectDir, ".zenloop"), 0700); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("session:\n  clients:\n    anthropic:\n      provider: anthropic\n      connection:\n        gateway: {url: %q, credential: {source: none}}\ndefaults:\n  model: {client: anthropic, id: fixture}\n  tools: []\n  skills: []\n  compaction: {enabled: false}\n", fixture.URL)
	if err := os.WriteFile(filepath.Join(projectDir, ".zenloop/config.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	server, err := New(ctx, Config{Binary: binary, RegistryPath: filepath.Join(t.TempDir(), "projects.json"), Host: "ui.test"})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	request := func(method, path string, body any) []byte {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, "http://ui.test/api/v2"+path, strings.NewReader(string(raw))).WithContext(ctx)
		req.AddCookie(&http.Cookie{Name: "zenloop-ui", Value: server.cookie})
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, req)
		if response.Code < 200 || response.Code >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, response.Code, response.Body.String())
		}
		return response.Body.Bytes()
	}
	var project Project
	if err := json.Unmarshal(request("POST", "/projects", map[string]string{"path": projectDir}), &project); err != nil {
		t.Fatal(err)
	}
	prefix := "/projects/" + project.ID + "/sessions"
	sessions := make([]api.Session, 2)
	for i := range sessions {
		if err := json.Unmarshal(request("POST", prefix, struct{}{}), &sessions[i]); err != nil {
			t.Fatal(err)
		}
	}
	for i, session := range sessions {
		route := prefix + "/" + session.ID + "/agents/" + session.RootAgentID
		request("POST", route+"/messages", api.MessageInput{Text: fmt.Sprintf("unique-project-task-%d", i), Urgency: "normal"})
		ticker := time.NewTicker(10 * time.Millisecond)
		for {
			var detail api.AgentDetail
			if err := json.Unmarshal(request("GET", route, nil), &detail); err != nil {
				t.Fatal(err)
			}
			if len(detail.Messages) == 2 && detail.Agent.Status == "idle" {
				break
			}
			select {
			case <-ctx.Done():
				ticker.Stop()
				t.Fatal("session did not complete")
			case <-ticker.C:
			}
		}
		ticker.Stop()
	}
	mu.Lock()
	priorInputs := len(inputs)
	mu.Unlock()
	if priorInputs != 2 {
		t.Fatalf("model calls %d", priorInputs)
	}
	mu.Lock()
	completedInputs := append([]string(nil), inputs...)
	mu.Unlock()
	for i, input := range completedInputs {
		if !strings.Contains(input, fmt.Sprintf("unique-project-task-%d", i)) || strings.Contains(input, fmt.Sprintf("unique-project-task-%d", 1-i)) {
			t.Fatalf("session history mixed: %s", input)
		}
	}
	server.mu.Lock()
	worker := server.workers[project.ID]
	server.mu.Unlock()
	request("POST", "/projects/"+project.ID+"/close", struct{}{})
	select {
	case <-worker.done:
	case <-ctx.Done():
		t.Fatal("worker did not stop")
	}
	var saved []api.Session
	if err := json.Unmarshal(request("GET", prefix, nil), &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved) != 2 {
		t.Fatalf("saved sessions: %+v", saved)
	}
	for _, session := range saved {
		if !session.Closed || session.Residency != "saved" {
			t.Fatalf("session %s should be saved: %+v", session.ID, session)
		}
	}
	first := sessions[0]
	route := prefix + "/" + first.ID
	var detail api.AgentDetail
	if err := json.Unmarshal(request("GET", route+"/agents/"+first.RootAgentID, nil), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Agent.ID != first.RootAgentID || len(detail.Messages) != 2 ||
		!strings.Contains(string(detail.Messages[1].Message), "fixture summary") {
		t.Fatalf("saved conversation changed: %+v", detail)
	}
	var restored api.Session
	if err := json.Unmarshal(request("POST", route+"/restore", struct{}{}), &restored); err != nil {
		t.Fatal(err)
	}
	if restored.ID != first.ID || restored.RootAgentID != first.RootAgentID ||
		restored.Closed || restored.Residency != "loaded" {
		t.Fatalf("restore changed identity or residency: %+v", restored)
	}
	mu.Lock()
	afterRestore := len(inputs)
	mu.Unlock()
	if afterRestore != priorInputs {
		t.Fatalf("restore made model calls: before %d, after %d", priorInputs, afterRestore)
	}

}
