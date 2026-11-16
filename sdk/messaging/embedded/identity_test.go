package embedded_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/wordid"
)

func TestReadableIdentities(t *testing.T) {
	b, ctx := setup(t, config())
	for _, n := range []int{0, wordid.BatchSize + 1} {
		if _, err := b.ReserveIDs(ctx, n); !errors.Is(err, messaging.ErrInvalidArgument) {
			t.Fatalf("count %d: %v", n, err)
		}
	}
	ids, err := b.ReserveIDs(ctx, wordid.BatchSize)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if !wordid.Valid(id) || seen[id] {
			t.Fatal("bad reservation", id)
		}
		seen[id] = true
	}
	agentID := "worker-" + ids[0]
	a, err := b.Register(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	channel, err := a.Subscribe(ctx, "team", messaging.ChannelOptions{})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := a.Publish(ctx, a.Inbox(), messaging.Outgoing{Body: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	for prefix, id := range map[string]string{"inbox": string(a.Inbox()), "channel": string(channel), "message": string(receipt.MessageID)} {
		if !strings.HasPrefix(id, prefix+"-") || !wordid.Valid(strings.TrimPrefix(id, prefix+"-")) {
			t.Fatalf("%s identity %q", prefix, id)
		}
	}
	messages, err := a.Peek(ctx, options())
	if err != nil || len(messages) != 1 || messages[0].From != agentID || messages[0].ID != receipt.MessageID {
		t.Fatalf("messages %+v %v", messages, err)
	}
}
