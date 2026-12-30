package mcp

import (
	"context"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

type discardConnection struct{ protocol.Connection }

func (discardConnection) Write(context.Context, jsonrpc.Message) error { return nil }
func TestCaptureReleaseRejectsLateCallsAndCancellationNotifications(t *testing.T) {
	owner := &rawTransport{pending: map[jsonrpc.ID]*rawCapture{}}
	conn := &rawConnection{Connection: discardConnection{}, owner: owner}
	id, err := jsonrpc.MakeID("call")
	if err != nil {
		t.Fatal(err)
	}
	for range 100 {
		capture := &rawCapture{}
		ctx := context.WithValue(t.Context(), captureKey{}, capture)
		if err := conn.Write(ctx, &jsonrpc.Request{ID: id, Method: "tools/call"}); err != nil {
			t.Fatal(err)
		}
		var workers sync.WaitGroup
		workers.Go(func() { owner.release(capture) })
		workers.Go(func() {
			_ = conn.Write(context.WithoutCancel(ctx), &jsonrpc.Request{Method: "notifications/cancelled"})
		})
		workers.Wait()
		if err := conn.Write(ctx, &jsonrpc.Request{ID: id, Method: "tools/call"}); err != nil {
			t.Fatal(err)
		}
		owner.mu.Lock()
		remaining := len(owner.pending)
		owner.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("released capture retained %d entries", remaining)
		}
	}
}
