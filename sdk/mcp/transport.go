package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxResponseBytes bounds each HTTP body, stream event, result, and decoded image.
const maxResponseBytes = 8 << 20

type headerTransport struct {
	base         http.RoundTripper
	headers      map[string]string
	origin       string
	authenticate func(context.Context, *http.Request) error
}

type authenticateError struct{ cause error }

// Keep callback diagnostics available to the host without putting them in agent-visible text.
func (e authenticateError) Error() string { return "authenticate MCP request failed" }
func (e authenticateError) Unwrap() error { return e.cause }

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if r.URL.Scheme+"://"+r.URL.Host == t.origin {
		for k, v := range t.headers {
			r.Header.Set(k, v)
		}
		if t.authenticate != nil {
			signingRequest := r.Clone(r.Context())
			if err := t.authenticate(signingRequest.Context(), signingRequest); err != nil {
				return nil, authenticateError{cause: err}
			}
			r.Header = signingRequest.Header.Clone()
		}
	}
	response, err := t.base.RoundTrip(r)
	if err == nil && !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		response.Body = &boundedBody{ReadCloser: response.Body, left: maxResponseBytes}
	}
	return response, err
}

type boundedBody struct {
	io.ReadCloser
	left int64
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.left == 0 {
		var probe [1]byte
		n, err := b.ReadCloser.Read(probe[:])
		if n > 0 {
			return 0, fmt.Errorf("MCP HTTP response exceeds %d MiB", maxResponseBytes>>20)
		}
		return 0, err
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	return n, err
}

// Raw capture keeps JSON values exact across the upstream SDK's any-valued fields.
// Only the active request owns its response; completed/canceled calls release entries.
type rawCapture struct {
	data       json.RawMessage
	id         jsonrpc.ID
	registered bool
	released   bool
}

type captureKey struct{}

type rawTransport struct {
	protocol.Transport
	mu      sync.Mutex
	pending map[jsonrpc.ID]*rawCapture
}

func (t *rawTransport) Connect(ctx context.Context) (protocol.Connection, error) {
	c, e := t.Transport.Connect(ctx)
	if e != nil {
		return nil, e
	}
	return &rawConnection{Connection: c, owner: t}, nil
}

type rawConnection struct {
	protocol.Connection
	owner *rawTransport
}

func (c *rawConnection) Write(ctx context.Context, message jsonrpc.Message) error {
	if request, ok := message.(*jsonrpc.Request); ok && request.ID.IsValid() {
		if capture, ok := ctx.Value(captureKey{}).(*rawCapture); ok {
			c.owner.mu.Lock()
			if !capture.released {
				capture.id = request.ID
				capture.registered = true
				c.owner.pending[request.ID] = capture
			}
			c.owner.mu.Unlock()
		}
	}
	return c.Connection.Write(ctx, message)
}

func (c *rawConnection) Read(ctx context.Context) (jsonrpc.Message, error) {
	message, e := c.Connection.Read(ctx)
	if response, ok := message.(*jsonrpc.Response); ok {
		c.owner.mu.Lock()
		if capture := c.owner.pending[response.ID]; capture != nil {
			capture.data = append(json.RawMessage(nil), response.Result...)
			delete(c.owner.pending, response.ID)
		}
		c.owner.mu.Unlock()
	}
	return message, e
}

func (t *rawTransport) release(c *rawCapture) json.RawMessage {
	t.mu.Lock()
	defer t.mu.Unlock()
	c.released = true
	if c.registered {
		delete(t.pending, c.id)
	}
	return c.data
}
