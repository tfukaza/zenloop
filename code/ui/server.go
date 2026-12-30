// Package ui hosts the optional local ZenLoop browser application.
package ui

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/code/api"
)

// Config supplies the installed worker and compiled SPA assets.
type Config struct {
	Binary, RegistryPath, Host string
	Assets                     fs.FS
}

// Server owns project workers until Close. Browser requests do not own sessions.
type Server struct {
	cfg               Config
	ctx               context.Context
	cancel            context.CancelFunc
	mu                sync.Mutex
	registry          *registry
	workers           map[string]*worker
	starting          map[string]chan struct{}
	clients           map[chan string]struct{}
	bootstrap, cookie string
	wg                sync.WaitGroup
	closed            bool
}

// New loads remembered projects without starting workers.
func New(ctx context.Context, cfg Config) (*Server, error) {
	r, err := loadRegistry(cfg.RegistryPath)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	return &Server{cfg: cfg, ctx: ctx, cancel: cancel, registry: r, workers: map[string]*worker{}, starting: map[string]chan struct{}{}, clients: map[chan string]struct{}{}, bootstrap: rand.Text(), cookie: rand.Text()}, nil
}

// BootstrapToken returns the one-use browser bootstrap credential.
func (s *Server) BootstrapToken() string { return s.bootstrap }

// Close stops all workers and joins owned event readers.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	s.cancel()
	workers := make([]*worker, 0, len(s.workers))
	for _, w := range s.workers {
		workers = append(workers, w)
	}
	s.mu.Unlock()
	for _, w := range workers {
		w.close()
	}
	s.wg.Wait()
}
func (s *Server) notify(data string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.clients {
		select {
		case c <- data:
		default:
			close(c)
			delete(s.clients, c)
		}
	}
}
func (s *Server) ensure(id string) (*worker, error) {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, fmt.Errorf("UI is shutting down")
		}
		if w := s.workers[id]; w != nil {
			select {
			case <-w.done:
				s.mu.Unlock()
				return nil, fmt.Errorf("project worker stopped; close and reopen project to restart")
			default:
				s.mu.Unlock()
				return w, nil
			}
		}
		if ready := s.starting[id]; ready != nil {
			s.mu.Unlock()
			select {
			case <-ready:
				continue
			case <-s.ctx.Done():
				return nil, s.ctx.Err()
			}
		}
		path := ""
		for _, p := range s.registry.projects {
			if p.ID == id {
				path = p.Path
			}
		}
		if path == "" {
			s.mu.Unlock()
			return nil, fmt.Errorf("unknown project")
		}
		ready := make(chan struct{})
		s.starting[id] = ready
		s.wg.Add(1)
		s.mu.Unlock()
		w, err := startWorker(s.ctx, s.cfg.Binary, path)
		s.mu.Lock()
		delete(s.starting, id)
		close(ready)
		if err == nil && !s.closed {
			s.workers[id] = w
			s.wg.Add(1)
			go s.observe(id, w)
		}
		closed := s.closed
		s.mu.Unlock()
		if closed && w != nil {
			w.close()
			s.wg.Done()
			return nil, fmt.Errorf("UI closed")
		}
		s.wg.Done()
		return w, err
	}
}
func (s *Server) observe(id string, w *worker) {
	defer s.wg.Done()
	defer s.notify(`{"project_id":"` + id + `"}`)
	for {
		resp, err := w.request(s.ctx, "GET", api.Prefix+"/events", nil)
		if err != nil {
			return
		}
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			if strings.HasPrefix(scanner.Text(), "data:") {
				s.notify(`{"project_id":"` + id + `"}`)
			}
		}
		resp.Body.Close()
		select {
		case <-s.ctx.Done():
			return
		case <-w.done:
			return
		case <-time.After(time.Second):
		}
	}
}

// Handler serves authenticated same-origin API requests and static assets.
func (s *Server) Handler() http.Handler {
	return http.NewCrossOriginProtection().Handler(http.HandlerFunc(s.serve))
}
func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.Host != s.cfg.Host {
		http.Error(w, "invalid host", 403)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.URL.Path == "/bootstrap" && r.Method == "GET" {
		s.mu.Lock()
		ok := s.bootstrap != "" && subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("token")), []byte(s.bootstrap)) == 1
		if ok {
			s.bootstrap = ""
		}
		s.mu.Unlock()
		if !ok {
			http.Error(w, "invalid bootstrap", 403)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "zenloop-ui", Value: s.cookie, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/", 303)
		return
	}
	cookie, err := r.Cookie("zenloop-ui")
	if err != nil || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(s.cookie)) != 1 {
		http.Error(w, "authentication required; use the startup link", 401)
		return
	}
	if r.URL.Path == api.Prefix+"/events" {
		s.events(w, r)
		return
	}
	if r.URL.Path == api.Prefix+"/projects" {
		s.projects(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, api.Prefix+"/projects/") {
		s.project(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		http.NotFound(w, r)
		return
	}
	if s.cfg.Assets == nil {
		http.Error(w, "UI assets unavailable; run code/scripts/build-ui.sh", 503)
		return
	}
	w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; style-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
	http.FileServer(http.FS(s.cfg.Assets)).ServeHTTP(w, r)
}
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
func (s *Server) projects(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case "GET":
		s.mu.Lock()
		out := append([]Project{}, s.registry.projects...)
		for i, p := range out {
			if worker := s.workers[p.ID]; worker != nil {
				out[i].Status = "running"
				select {
				case <-worker.done:
					out[i].Status = "failed"
				default:
				}
			}
		}
		s.mu.Unlock()
		writeJSON(w, out)
	case "POST":
		var req struct {
			Path string `json:"path"`
		}
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
		d.DisallowUnknownFields()
		if d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid project request", 400)
			return
		}
		s.mu.Lock()
		p, err := s.registry.open(req.Path)
		s.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if _, err = s.ensure(p.ID); err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		p.Status = "running"
		writeJSON(w, p)
		s.notify(`{}`)
	default:
		w.WriteHeader(405)
	}
}
func (s *Server) project(w http.ResponseWriter, r *http.Request) {
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, api.Prefix+"/projects/"), "/", 2)
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	id, rest := parts[0], parts[1]
	s.mu.Lock()
	exists := false
	for _, p := range s.registry.projects {
		if p.ID == id {
			exists = true
		}
	}
	s.mu.Unlock()
	if !exists {
		http.NotFound(w, r)
		return
	}
	if rest == "close" && r.Method == "POST" {
		s.mu.Lock()
		starting := s.starting[id]
		s.mu.Unlock()
		if starting != nil {
			select {
			case <-starting:
			case <-r.Context().Done():
				return
			}
		}
		s.mu.Lock()
		worker := s.workers[id]
		delete(s.workers, id)
		s.mu.Unlock()
		if worker != nil {
			worker.close()
		}
		writeJSON(w, map[string]bool{"closed": true})
		s.notify(`{}`)
		return
	}
	if rest != "sessions" && !strings.HasPrefix(rest, "sessions/") {
		http.NotFound(w, r)
		return
	}
	worker, err := s.ensure(id)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	resp, err := worker.request(r.Context(), r.Method, api.Prefix+"/"+rest, http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "worker unavailable", 502)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	f, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "stream unavailable", 500)
		return
	}
	c := make(chan string, 1)
	s.mu.Lock()
	s.clients[c] = struct{}{}
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.clients, c); s.mu.Unlock() }()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, "event: ready\ndata: {}\n\n")
	f.Flush()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Second))
		select {
		case data, open := <-c:
			if !open {
				return
			}
			if _, err := fmt.Fprintf(w, "event: changed\ndata: %s\n\n", data); err != nil {
				return
			}
			f.Flush()
		case <-ticker.C:
			if _, err := io.WriteString(w, ": heartbeat\n\n"); err != nil {
				return
			}
			f.Flush()
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		}
	}
}

// OpenProject remembers and starts a project supplied by the launcher.
func (s *Server) OpenProject(path string) error {
	s.mu.Lock()
	p, err := s.registry.open(path)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	_, err = s.ensure(p.ID)
	return err
}

type worker struct {
	cmd        *exec.Cmd
	input      io.WriteCloser
	url, token string
	done       chan struct{}
	err        error
}

func startWorker(ctx context.Context, binary, path string) (*worker, error) {
	cmd := exec.Command(binary, "serve", "--cwd", path, "--listen", "127.0.0.1:0")
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		input.Close()
		return nil, err
	}
	w := &worker{cmd: cmd, input: input, token: rand.Text(), done: make(chan struct{})}
	go func() { w.err = cmd.Wait(); close(w.done) }()
	fail := func(err error) (*worker, error) { input.Close(); cmd.Process.Kill(); <-w.done; return nil, err }
	if err = json.NewEncoder(input).Encode(api.Startup{Token: w.token}); err != nil {
		return fail(err)
	}
	result := make(chan api.Ready, 1)
	go func() {
		var r api.Ready
		if json.NewDecoder(io.LimitReader(output, 4096)).Decode(&r) == nil {
			result <- r
		}
	}()
	select {
	case r := <-result:
		u, e := url.Parse(r.URL)
		if e != nil || r.Version != api.Version || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Port() == "" {
			return fail(fmt.Errorf("invalid worker readiness"))
		}
		ip := net.ParseIP(u.Hostname())
		if ip == nil || !ip.IsLoopback() {
			return fail(fmt.Errorf("worker is not on loopback"))
		}
		w.url = r.URL
		return w, nil
	case <-w.done:
		input.Close()
		return nil, fmt.Errorf("worker exited before readiness: %v", w.err)
	case <-time.After(10 * time.Second):
		return fail(fmt.Errorf("worker startup timed out"))
	case <-ctx.Done():
		return fail(ctx.Err())
	}
}
func (w *worker) close() {
	w.input.Close()
	select {
	case <-w.done:
	case <-time.After(10 * time.Second):
		w.cmd.Process.Kill()
		<-w.done
	}
}
func (w *worker) request(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, w.url+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+w.token)
	req.Header.Set("Content-Type", "application/json")
	return http.DefaultClient.Do(req)
}

// Project identifies a remembered directory. Worker state is never persisted.
type Project struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}
type registry struct {
	path     string
	projects []Project
}

func loadRegistry(path string) (*registry, error) {
	r := &registry{path: path, projects: []Project{}}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	var doc struct {
		Version  int       `json:"version"`
		Projects []Project `json:"projects"`
	}
	if err = json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Version != 1 {
		return nil, fmt.Errorf("unsupported project registry version")
	}
	for _, p := range doc.Projects {
		p.Status = "inactive"
		p.Error = ""
		r.projects = append(r.projects, p)
	}
	return r, nil
}
func (r *registry) open(path string) (Project, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return Project{}, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return Project{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return Project{}, err
	}
	if !info.IsDir() {
		return Project{}, fmt.Errorf("project must be a directory")
	}
	for _, p := range r.projects {
		if p.Path == path {
			return p, nil
		}
	}
	p := Project{ID: rand.Text(), Path: path, Status: "inactive"}
	r.projects = append(r.projects, p)
	if err = r.save(); err != nil {
		r.projects = r.projects[:len(r.projects)-1]
		return Project{}, err
	}
	return p, nil
}
func (r *registry) save() error {
	if err := os.MkdirAll(filepath.Dir(r.path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(struct {
		Version  int       `json:"version"`
		Projects []Project `json:"projects"`
	}{1, r.projects})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(r.path), ".projects-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), r.path)
}
