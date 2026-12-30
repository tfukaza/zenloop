package ui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	s, err := New(context.Background(), Config{RegistryPath: filepath.Join(t.TempDir(), "projects.json"), Host: "ui.test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}
func TestBrowserBoundary(t *testing.T) {
	s := newTestServer(t)
	for _, tc := range []struct {
		name, host, origin, cookie, path string
		want                             int
	}{
		{"no authentication", "ui.test", "", "", "/api/v1/projects", 401},
		{"wrong host", "evil.test", "", s.cookie, "/api/v1/projects", 403},
		{"foreign origin", "ui.test", "https://evil.test", s.cookie, "/api/v1/projects", 403},
		{"authenticated", "ui.test", "http://ui.test", s.cookie, "/api/v1/projects", 200},
		{"superseded route", "ui.test", "http://ui.test", s.cookie, "/api/v2/projects", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			method := "GET"
			if tc.origin == "https://evil.test" {
				method = "POST"
			}
			r := httptest.NewRequest(method, "http://"+tc.host+tc.path, nil)
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.cookie != "" {
				r.AddCookie(&http.Cookie{Name: "zenloop-ui", Value: tc.cookie})
			}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d: %s", w.Code, w.Body.String())
			}
		})
	}
	token := s.BootstrapToken()
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://ui.test/bootstrap?token="+token, nil))
		want := 303
		if i == 1 {
			want = 403
		}
		if w.Code != want {
			t.Fatalf("bootstrap %d: %d", i, w.Code)
		}
	}
}
func TestUnknownProjectCannotProxy(t *testing.T) {
	s := newTestServer(t)
	r := httptest.NewRequest("GET", "http://ui.test/api/v1/projects/http:evil/sessions", nil)
	r.AddCookie(&http.Cookie{Name: "zenloop-ui", Value: s.cookie})
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}
func TestSlowSubscriberDisconnected(t *testing.T) {
	s := newTestServer(t)
	c := make(chan string, 1)
	s.clients[c] = struct{}{}
	s.notify("first")
	s.notify("second")
	if _, ok := s.clients[c]; ok {
		t.Fatal("slow subscriber retained")
	}
	<-c
	if _, ok := <-c; ok {
		t.Fatal("slow subscriber not closed")
	}
}
func workerScript(t *testing.T, url string, version int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "worker")
	ready, _ := json.Marshal(map[string]any{"version": version, "url": url})
	script := "#!/bin/sh\nread startup\nprintf '%s\\n' '" + string(ready) + "'\ncat >/dev/null\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}
func TestWorkerReadinessAndEOF(t *testing.T) {
	w, err := startWorker(context.Background(), workerScript(t, "http://127.0.0.1:1234", 1), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w.close()
	select {
	case <-w.done:
	default:
		t.Fatal("worker not joined")
	}
	for _, tc := range []struct {
		url     string
		version int
	}{{"http://127.0.0.1:1234", 2}, {"http://example.com:1234", 1}, {"http://127.0.0.1:1234?secret=x", 1}} {
		if w, err := startWorker(context.Background(), workerScript(t, tc.url, tc.version), t.TempDir()); err == nil {
			w.close()
			t.Fatal("accepted invalid ready")
		}
	}
}
func TestProxyUsesPrivateWorkerToken(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			t.Error("missing private authentication")
		}
		if r.URL.Path == "/api/v1/events" {
			return
		}
		if r.URL.Path != "/api/v1/sessions" {
			t.Errorf("path %s", r.URL.Path)
		}
		io.WriteString(w, "[]")
	}))
	defer upstream.Close()
	s := newTestServer(t)
	s.cfg.Binary = workerScript(t, upstream.URL, 1)
	s.mu.Lock()
	p, err := s.registry.open(t.TempDir())
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "http://ui.test/api/v1/projects/"+p.ID+"/sessions", nil)
	r.AddCookie(&http.Cookie{Name: "zenloop-ui", Value: s.cookie})
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || w.Body.String() != "[]" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestRegistryCanonicalAndReload(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(t.TempDir(), "projects.json")
	r, err := loadRegistry(state)
	if err != nil {
		t.Fatal(err)
	}
	a, err := r.open(dir)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	b, err := r.open(alias)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != b.ID {
		t.Fatal("duplicate project")
	}
	restored, err := loadRegistry(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(restored.projects) != 1 || restored.projects[0].Path != a.Path {
		t.Fatal("project not restored")
	}
	if _, err = r.open(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("accepted missing directory")
	}
}
