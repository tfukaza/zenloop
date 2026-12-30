// Command traffic measures Broker HTTP traffic in separate diagnostic runs.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"sync"
	"time"
)

const maxBody = 64 << 20

// The proxy classifies observed broker HTTP traffic without importing the private protocol.
const (
	operationPath = "/v1/op"
	eventsPath    = "/v1/events"
)

type counters struct {
	Requests           int64 `json:"requests"`
	RequestBytes       int64 `json:"request_body_bytes"`
	ResponseBytes      int64 `json:"response_body_bytes"`
	Errors             int64 `json:"errors"`
	TransportErrors    int64 `json:"transport_errors"`
	NotificationFrames int64 `json:"notification_frames"`
}

type snapshot struct {
	counters
	Phase       string              `json:"phase"`
	Connections int64               `json:"connections"`
	WireRead    int64               `json:"wire_read_bytes"`
	WireWritten int64               `json:"wire_written_bytes"`
	ByOperation map[string]counters `json:"by_operation"`
	Statuses    map[int]int64       `json:"statuses"`
}

type meter struct {
	mu      sync.Mutex
	s       snapshot
	closing bool
	active  sync.WaitGroup
}

func (m *meter) stats() snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.s
	s.ByOperation = make(map[string]counters, len(m.s.ByOperation))
	for k, v := range m.s.ByOperation {
		s.ByOperation[k] = v
	}
	s.Statuses = make(map[int]int64, len(m.s.Statuses))
	for k, v := range m.s.Statuses {
		s.Statuses[k] = v
	}
	return s
}

func (m *meter) add(op string, change func(*counters)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.s.ByOperation == nil {
		m.s.ByOperation = make(map[string]counters)
	}
	c := m.s.ByOperation[op]
	change(&c)
	m.s.ByOperation[op] = c
	change(&m.s.counters)
}

type measuredListener struct {
	net.Listener
	meter *meter
}
type measuredConn struct {
	net.Conn
	meter *meter
}

func (l measuredListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.meter.mu.Lock()
	l.meter.s.Connections++
	l.meter.mu.Unlock()
	return measuredConn{c, l.meter}, nil
}
func (c measuredConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.meter.mu.Lock()
	c.meter.s.WireRead += int64(n)
	c.meter.mu.Unlock()
	return n, err
}
func (c measuredConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.meter.mu.Lock()
	c.meter.s.WireWritten += int64(n)
	c.meter.mu.Unlock()
	return n, err
}

type measuredResponse struct {
	http.ResponseWriter
	meter  *meter
	op     string
	events bool
	status int
}

func (w *measuredResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *measuredResponse) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.meter.mu.Lock()
	if w.meter.s.Statuses == nil {
		w.meter.s.Statuses = make(map[int]int64)
	}
	w.meter.s.Statuses[status]++
	w.meter.mu.Unlock()
	if status >= 400 {
		w.meter.add(w.op, func(c *counters) { c.Errors++ })
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *measuredResponse) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(p)
	w.meter.add(w.op, func(c *counters) {
		c.ResponseBytes += int64(n)
		if w.events && w.status >= 200 && w.status < 300 {
			c.NotificationFrames += int64(bytes.Count(p[:n], []byte{'\n'}))
		}
	})
	return n, err
}

func handler(target string, m *meter) (http.Handler, *http.Transport) {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", target)
	}}
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "broker"})
	proxy.Transport = transport
	proxy.FlushInterval = -1
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, _ error) {
		mw := w.(*measuredResponse)
		m.add(mw.op, func(c *counters) { c.TransportErrors++ })
		http.Error(w, "upstream transport failed", http.StatusBadGateway)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		if m.closing {
			m.mu.Unlock()
			http.Error(w, "proxy closing", http.StatusServiceUnavailable)
			return
		}
		m.active.Add(1)
		m.mu.Unlock()
		defer m.active.Done()
		op := r.Method + " " + r.URL.Path
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		_ = r.Body.Close()
		if r.URL.Path == operationPath {
			var operation struct{ Kind string }
			if json.Unmarshal(body, &operation) != nil || operation.Kind == "" {
				op += " invalid"
			} else {
				op += " " + operation.Kind
			}
		}
		m.add(op, func(c *counters) { c.Requests++; c.RequestBytes += int64(len(body)) })
		mw := &measuredResponse{ResponseWriter: w, meter: m, op: op, events: r.URL.Path == eventsPath}
		if err != nil {
			http.Error(mw, "request read failed", http.StatusBadRequest)
			return
		}
		if len(body) > maxBody {
			http.Error(mw, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		proxy.ServeHTTP(mw, r)
	}), transport
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	socket := flag.String("socket", "", "private incoming Unix socket")
	target := flag.String("target", "", "Broker Unix socket")
	flag.Parse()
	if *socket == "" || *target == "" {
		return errors.New("socket and target are required")
	}
	return serve(*socket, *target, os.Stdin, os.Stdout)
}

func serve(socket, target string, input io.Reader, output io.Writer) error {
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(socket, 0600); err != nil {
		return err
	}
	m := &meter{}
	h, transport := handler(target, m)
	defer transport.CloseIdleConnections()
	server := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(measuredListener{listener, m}) }()
	shutdown := func() {
		m.mu.Lock()
		m.closing = true
		m.mu.Unlock()
		_ = server.Close()
		m.active.Wait()
	}
	defer func() { shutdown(); <-done }()
	encoder := json.NewEncoder(output)
	if err := encoder.Encode(map[string]any{"kind": "ready"}); err != nil {
		return err
	}
	scanner := bufio.NewScanner(input)
	for scanner.Scan() {
		var command struct{ Kind, Name string }
		if err := json.Unmarshal(scanner.Bytes(), &command); err != nil {
			return err
		}
		switch command.Kind {
		case "phase":
			m.mu.Lock()
			m.s.Phase = command.Name
			m.mu.Unlock()
		case "stats":
		case "close":
			shutdown()
		default:
			return fmt.Errorf("unknown command %q", command.Kind)
		}
		if err := encoder.Encode(map[string]any{"kind": command.Kind, "stats": m.stats()}); err != nil {
			return err
		}
		if command.Kind == "close" {
			return nil
		}
	}
	return scanner.Err()
}
