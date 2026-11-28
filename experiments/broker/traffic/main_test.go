package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func proxyFixture(t *testing.T, upstream http.Handler) (*http.Client, string, *meter, func()) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ztraffic-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "upstream.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: upstream}
	done := make(chan struct{})
	go func() { _ = server.Serve(listener); close(done) }()
	t.Cleanup(func() { _ = server.Close(); <-done })
	m := &meter{}
	h, transport := handler(socket, m)
	proxy := httptest.NewUnstartedServer(h)
	proxy.Listener = measuredListener{proxy.Listener, m}
	proxy.Start()
	t.Cleanup(func() { proxy.Close(); transport.CloseIdleConnections() })
	client := proxy.Client()
	client.Timeout = 5 * time.Second
	return client, proxy.URL, m, proxy.CloseClientConnections
}

func TestProxyPreservesBodiesAndSeparatesOperations(t *testing.T) {
	client, address, m, _ := proxyFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test") != "kept" {
			t.Error("header lost")
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.Copy(w, r.Body)
	}))
	bodies := []string{`{"Kind":"publish","Secret":"must-not-be-recorded","Sequence":1}`, `{"Kind":"peek","Sequence":2}`, `{broken`}
	var total int64
	for _, body := range bodies {
		req, _ := http.NewRequest(http.MethodPost, address+"/v2/op", strings.NewReader(body))
		req.Header.Set("X-Test", "kept")
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || string(got) != body || response.StatusCode != http.StatusCreated {
			t.Fatalf("response=%q status=%d error=%v", got, response.StatusCode, err)
		}
		total += int64(len(body))
	}
	s := m.stats()
	if s.Requests != 3 || s.RequestBytes != total || s.ResponseBytes != total || s.Connections != 1 || s.Errors != 0 || s.Statuses[201] != 3 {
		t.Fatalf("stats=%+v", s)
	}
	for _, op := range []string{"publish", "peek", "invalid"} {
		if s.ByOperation["POST /v2/op "+op].Requests != 1 {
			t.Fatalf("missing operation %s: %+v", op, s)
		}
	}
	if len(s.ByOperation) != 3 {
		t.Fatalf("unexpected operation data: %+v", s.ByOperation)
	}
	if s.WireRead <= total || s.WireWritten <= total {
		t.Fatalf("wire counters omit HTTP headers: %+v", s)
	}
}

func TestProxyCountsStreamingFramesBeforeEOFAndAcrossPhases(t *testing.T) {
	advance := make(chan struct{})
	finished := make(chan struct{})
	client, address, m, disconnect := proxyFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, "{\"Ready\":")
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, "true}\n")
		w.(http.Flusher).Flush()
		select {
		case <-advance:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "{}\n{}\npartial")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, address+"/v2/events", nil)
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	line, err := reader.ReadString('\n')
	if err != nil || line != "{\"Ready\":true}\n" {
		t.Fatalf("first frame=%q error=%v", line, err)
	}
	before := m.stats()
	if before.NotificationFrames != 1 {
		t.Fatalf("first frame count=%d", before.NotificationFrames)
	}
	m.mu.Lock()
	m.s.Phase = "active"
	m.mu.Unlock()
	close(advance)
	remaining := make([]byte, len("{}\n{}\npartial"))
	if _, err := io.ReadFull(reader, remaining); err != nil {
		t.Fatal(err)
	}
	after := m.stats()
	if after.NotificationFrames != 3 || after.NotificationFrames-before.NotificationFrames != 2 || after.Phase != "active" || string(remaining) != "{}\n{}\npartial" {
		t.Fatalf("stream counters: %+v", after)
	}
	disconnect()
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("disconnect did not cancel upstream")
	}
}

func TestProxyRejectsOversizedBodyAndCountsTransportErrors(t *testing.T) {
	m := &meter{}
	h, transport := handler(filepath.Join(t.TempDir(), "absent.sock"), m)
	defer transport.CloseIdleConnections()
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v2/open", strings.NewReader("{}")))
	if recorder.Code != 502 || m.stats().TransportErrors != 1 || m.stats().Errors != 1 {
		t.Fatalf("transport stats=%+v", m.stats())
	}
	failedEvents := httptest.NewRecorder()
	h.ServeHTTP(failedEvents, httptest.NewRequest(http.MethodGet, "/v2/events", nil))
	if m.stats().NotificationFrames != 0 {
		t.Fatal("error page counted as notification")
	}
	recorder = httptest.NewRecorder()
	h.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v2/open", io.LimitReader(zeroReader{}, maxBody+1)))
	s := m.stats()
	if recorder.Code != 413 || s.TransportErrors != 2 || s.Errors != 3 || s.RequestBytes != maxBody+3 {
		t.Fatalf("bounds stats=%+v", s)
	}
}

func TestProxyCloseJoinsBlockedStream(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ztraffic-close-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	upstreamSocket, proxySocket := filepath.Join(dir, "u.sock"), filepath.Join(dir, "p.sock")
	listener, err := net.Listen("unix", upstreamSocket)
	if err != nil {
		t.Fatal(err)
	}
	upstreamFinished := make(chan struct{})
	upstream := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(upstreamFinished)
		_, _ = io.WriteString(w, "{}\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})}
	upstreamDone := make(chan struct{})
	go func() { _ = upstream.Serve(listener); close(upstreamDone) }()
	t.Cleanup(func() { _ = upstream.Close(); <-upstreamDone })
	input, commands := io.Pipe()
	output, replies := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- serve(proxySocket, upstreamSocket, input, replies); replies.Close() }()
	t.Cleanup(func() { commands.Close(); output.Close(); input.Close() })
	decoded := make(chan map[string]any, 2)
	go func() {
		decoder := json.NewDecoder(output)
		for {
			var reply map[string]any
			if decoder.Decode(&reply) != nil {
				return
			}
			decoded <- reply
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	select {
	case reply := <-decoded:
		if reply["kind"] != "ready" {
			t.Fatal(reply)
		}
	case <-ctx.Done():
		t.Fatal("proxy not ready")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", proxySocket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Get("http://broker/v2/events")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if _, err := bufio.NewReader(response.Body).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(commands, "{\"kind\":\"close\"}\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case reply := <-decoded:
		if reply["kind"] != "close" {
			t.Fatal(reply)
		}
	case <-ctx.Done():
		t.Fatal("no close reply")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("proxy failed to exit")
	}
	select {
	case <-upstreamFinished:
	case <-ctx.Done():
		t.Fatal("upstream did not cancel")
	}
}

type partialResponse struct{ header http.Header }

func (w partialResponse) Header() http.Header       { return w.header }
func (w partialResponse) WriteHeader(int)           {}
func (w partialResponse) Write([]byte) (int, error) { return 3, errors.New("partial write") }
func TestResponseCountersUseSuccessfulBytes(t *testing.T) {
	m := &meter{}
	w := &measuredResponse{ResponseWriter: partialResponse{make(http.Header)}, meter: m, op: "GET /v2/events", events: true}
	n, err := w.Write([]byte("{}\n{}\n"))
	if n != 3 || err == nil || m.stats().ResponseBytes != 3 || m.stats().NotificationFrames != 1 {
		t.Fatalf("stats=%+v n=%d err=%v", m.stats(), n, err)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }
