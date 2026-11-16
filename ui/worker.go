package ui

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"time"
)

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
	if err = json.NewEncoder(input).Encode(map[string]string{"token": w.token}); err != nil {
		return fail(err)
	}
	type ready struct {
		Version int    `json:"version"`
		URL     string `json:"url"`
	}
	result := make(chan ready, 1)
	go func() {
		var r ready
		if json.NewDecoder(io.LimitReader(output, 4096)).Decode(&r) == nil {
			result <- r
		}
	}()
	select {
	case r := <-result:
		u, e := url.Parse(r.URL)
		if e != nil || r.Version != 1 || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Port() == "" {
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
