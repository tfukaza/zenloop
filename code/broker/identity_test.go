package broker_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	wire "github.com/tfukaza/zenloop/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/wordid"
)

func TestIdentityReservationsReplayAndRestart(t *testing.T) {
	g := startBroker(t, nil)
	opened := rawOpen(t, g)
	request := credentials(g, opened, 1, "reserve_ids")
	request.ReserveCount = wordid.BatchSize
	first := rawCall(t, g.cfg.SocketPath, wire.OperationPath, request)
	if first.Code != "" || len(first.IDs) != wordid.BatchSize {
		t.Fatalf("reserve: %+v", first)
	}
	if replay := rawCall(t, g.cfg.SocketPath, wire.OperationPath, request); !reflect.DeepEqual(first, replay) {
		t.Fatalf("replay changed reservation: %+v", replay)
	}
	client := privateValkey(t, g)
	key := "zlc-broker:{" + g.cfg.Namespace + "}:wordids"
	counters, err := client.Do(t.Context(), client.B().Hgetall().Key(key).Build()).AsStrMap()
	client.Close()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, id := range first.IDs {
		if !wordid.Valid(id) || seen[id] {
			t.Fatal("invalid ID", id)
		}
		seen[id] = true
		i := strings.LastIndexByte(id, '-')
		issued, _ := strconv.ParseUint(id[i+1:], 10, 64)
		stored, _ := strconv.ParseUint(counters[id[:i]], 10, 64)
		if stored < issued {
			t.Fatalf("unpersisted allocation %q, counters=%v", id, counters)
		}
	}
	g.stop(t)
	g.start(t)
	if replay := rawCall(t, g.cfg.SocketPath, wire.OperationPath, request); !reflect.DeepEqual(first, replay) {
		t.Fatalf("restart replay changed reservation: %+v", replay)
	}
	client = privateValkey(t, g)
	restored, err := client.Do(t.Context(), client.B().Hgetall().Key(key).Build()).AsStrMap()
	client.Close()
	if err != nil || !reflect.DeepEqual(counters, restored) {
		t.Fatalf("counter recovery: %v %v", restored, err)
	}
	c := g.client(t)
	next, err := c.ReserveIDs(t.Context(), wordid.BatchSize)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range next {
		if !wordid.Valid(id) || seen[id] {
			t.Fatal("reused reserved identity", id)
		}
		seen[id] = true
	}
	for _, n := range []int{0, wordid.BatchSize + 1} {
		if _, err := c.ReserveIDs(t.Context(), n); !errors.Is(err, messaging.ErrInvalidArgument) {
			t.Fatalf("invalid count %d: %v", n, err)
		}
	}
}
func TestIdentityReservationsAcrossClientsAndLostReply(t *testing.T) {
	g := startBroker(t, nil)
	proxy := newFaultProxy(t, g)
	first := remoteClient(t, proxy.socket, g.cfg.Namespace)
	fault := proxy.arm(t, "reserve_ids", false)
	ids, err := first.ReserveIDs(t.Context(), wordid.BatchSize)
	if err != nil {
		t.Fatal(err)
	}
	await(t, fault.reached)
	if !reflect.DeepEqual(ids, fault.result.IDs) {
		t.Fatal("lost-reply recovery changed reservation")
	}
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	clients := []messaging.Broker{first, g.client(t), g.client(t), g.client(t)}
	var wg sync.WaitGroup
	batches := make(chan []string, len(clients))
	for _, c := range clients {
		wg.Go(func() {
			ids, err := c.ReserveIDs(t.Context(), wordid.BatchSize)
			if err != nil {
				t.Error(err)
				return
			}
			batches <- ids
		})
	}
	wg.Wait()
	close(batches)
	for ids := range batches {
		for _, id := range ids {
			if !wordid.Valid(id) || seen[id] {
				t.Fatal("duplicate across clients", id)
			}
			seen[id] = true
		}
	}
	if len(seen) != (len(clients)+1)*wordid.BatchSize {
		t.Fatal("missing IDs", len(seen))
	}
}
func TestBrokerReadableMessagingIdentities(t *testing.T) {
	g := startBroker(t, nil)
	b := g.client(t)
	ids, err := b.ReserveIDs(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	agentID := "worker-" + ids[0]
	a := registered(t, b, agentID)
	channel := channelSubscribe(t, a, "team", messaging.ChannelOptions{})
	receipt := published(t, a, a.Inbox(), "hello", messaging.Normal)
	for prefix, id := range map[string]string{"inbox": string(a.Inbox()), "channel": string(channel), "message": string(receipt.MessageID)} {
		if !strings.HasPrefix(id, prefix+"-") || !wordid.Valid(strings.TrimPrefix(id, prefix+"-")) {
			t.Fatalf("%s: %q", prefix, id)
		}
	}
	messages := pending(t, a)
	if len(messages) != 1 || messages[0].From != agentID || messages[0].ID != receipt.MessageID {
		t.Fatalf("messages %+v", messages)
	}
}

func TestIdentityReservationPersistenceFailure(t *testing.T) {
	g := startBroker(t, nil)
	broker := g.client(t)
	client := privateValkey(t, g)
	key := "zlc-broker:{" + g.cfg.Namespace + "}:wordids"
	if err := client.Do(t.Context(), client.B().Set().Key(key).Value("wrong type").Build()).Error(); err != nil {
		client.Close()
		t.Fatal(err)
	}
	client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	ids, err := broker.ReserveIDs(ctx, wordid.BatchSize)
	if err == nil || len(ids) != 0 {
		t.Fatalf("failed persistence issued IDs: %v %v", ids, err)
	}
	await(t, g.server.Done())
	g.stop(t)
	stop := startRawValkey(t, g)
	defer stop()
	client = privateValkey(t, g)
	defer client.Close()
	persisted, err := client.Do(t.Context(), client.B().Hgetall().Key("zlc-broker:{"+g.cfg.Namespace+"}:clients").Build()).AsStrMap()
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted) == 0 {
		t.Fatal("missing persisted client")
	}
	for _, raw := range persisted {
		var record struct {
			Sequence uint64
			Result   wire.Response
		}
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			t.Fatal(err)
		}
		if record.Sequence != 0 || len(record.Result.IDs) != 0 {
			t.Fatal("failed reservation became a replayable success")
		}
	}
}
