package garden_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	wire "github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func TestEmptyNonWaitingConsumeDoesNotReserveInbox(t *testing.T) {
	for _, urgentOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "empty", true: "normal-message-excluded"}[urgentOnly], func(t *testing.T) {
			g := startGarden(t, nil)
			a := newRawAgent(t, g, "receiver")
			sender := registered(t, g.client(t), "sender")
			if urgentOnly {
				published(t, sender, a.inbox, "normal", messaging.Normal)
			}
			request := credentials(g, a.opened, a.sequence+1, "begin_consume")
			request.AgentID, request.Inbox, request.Token = []byte(a.id), a.inbox, "empty"
			request.Read = readOptions()
			request.Read.UrgentOnly = urgentOnly
			first := rawCall(t, g.cfg.SocketPath, wire.OperationPath, request)
			a.sequence++
			if first.Code != "" || len(first.Messages) != 0 {
				t.Fatalf("empty consume: %+v", first)
			}
			if !urgentOnly {
				published(t, sender, a.inbox, "normal", messaging.Normal)
			}
			if replay := rawCall(t, g.cfg.SocketPath, wire.OperationPath, request); !reflect.DeepEqual(replay, first) {
				t.Fatalf("empty replay changed after publication: %+v / %+v", replay, first)
			}
			next := a.call(t, "begin_consume", func(q *wire.Request) { q.Token, q.Read = "next", readOptions() })
			if next.Code != "" || len(next.Messages) != 1 || string(next.Messages[0].Body) != "normal" {
				t.Fatalf("empty consume reserved inbox or lost message: %+v", next)
			}
			if r := a.call(t, "commit_consume", func(q *wire.Request) { q.Token = "next" }); r.Code != "" || r.Count != 1 {
				t.Fatalf("commit: %+v", r)
			}
			if r := a.call(t, "begin_consume", func(q *wire.Request) { q.Token, q.Read = "empty-again", readOptions() }); r.Code != "" || len(r.Messages) != 0 {
				t.Fatalf("empty again: %+v", r)
			}
			if r := a.call(t, "unregister", nil); r.Code != "" {
				t.Fatalf("empty consume prevented unregister: %+v", r)
			}
		})
	}
}

func TestLostEmptyConsumeReplyDoesNotReserveInbox(t *testing.T) {
	g := startGarden(t, nil)
	proxy := newFaultProxy(t, g)
	c := remoteClient(t, proxy.socket, g.cfg.Namespace)
	a := registered(t, c, "receiver")
	fault := proxy.arm(t, "begin_consume", false)
	n, err := a.Consume(t.Context(), readOptions(), func(context.Context, []messaging.Message) error { return errors.New("empty handler ran") })
	if n != 0 || err != nil {
		t.Fatalf("empty recovery: %d %v", n, err)
	}
	await(t, fault.reached)
	sender := registered(t, g.client(t), "sender")
	published(t, sender, a.Inbox(), "later", messaging.Normal)
	if n, err := a.Consume(t.Context(), readOptions(), func(_ context.Context, messages []messaging.Message) error {
		if len(messages) != 1 || messages[0].Body != "later" {
			return errors.New("later publication lost")
		}
		return nil
	}); n != 1 || err != nil {
		t.Fatalf("later consume: %d %v", n, err)
	}
	if err := c.Unregister(t.Context(), a.ID()); err != nil {
		t.Fatal(err)
	}
}
