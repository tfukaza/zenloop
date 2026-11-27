package mcp

import (
	"context"
	"encoding/json"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"sync"
)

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
