//go:build !embeddedonly

package messaging

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/valkey-io/valkey-go"
)

// ValkeyConfig is experimental. Tuned changes buffers/caches, not queue semantics.
// One client is shared per host process; BLOCK reads may use dedicated connections.
type ValkeyConfig struct {
	Address   string
	Namespace string
	Inboxes   []string
	Limits    Limits
	Tuned     bool
}

type valkeyQueue struct {
	client    valkey.Client
	keys      map[string]string
	consumers map[string]*sync.Mutex
	budget    string
	limits    Limits
	closed    atomic.Bool
	ctx       context.Context
	cancel    context.CancelFunc
}

// NewValkey connects only when explicitly called. It never launches a server.
// This single-node prototype assumes one consumer owner per inbox. It does not
// implement distributed identity ownership, crash recovery, or exactly-once saves.
func NewValkey(ctx context.Context, cfg ValkeyConfig) (Queue, error) {
	if err := cfg.Limits.validate(); err != nil {
		return nil, err
	}
	if err := validateNames(cfg.Inboxes); err != nil {
		return nil, err
	}
	if cfg.Namespace == "" || strings.ContainsAny(cfg.Namespace, "{}\r\n") {
		return nil, errors.New("valid namespace required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	opts := valkey.ClientOption{InitAddress: []string{cfg.Address}, ForceSingleClient: true, AlwaysPipelining: true, DisableRetry: true}
	if cfg.Tuned {
		opts.DisableCache = true
		opts.PipelineMultiplex = -1
		opts.RingScaleEachConn = 8
		opts.ReadBufferEachConn = 16 << 10
		opts.WriteBufferEachConn = 16 << 10
		opts.BlockingPoolSize = max(2, len(cfg.Inboxes)+1)
	}
	client, err := valkey.NewClient(opts)
	if err != nil {
		return nil, err
	}
	ownedCtx, cancel := context.WithCancel(context.Background())
	q := &valkeyQueue{client: client, keys: make(map[string]string), consumers: make(map[string]*sync.Mutex), budget: "zenloop:{" + cfg.Namespace + "}:budget", limits: cfg.Limits, ctx: ownedCtx, cancel: cancel}
	for _, name := range cfg.Inboxes {
		key := "zenloop:{" + cfg.Namespace + "}:inbox:" + name
		q.keys[name] = key
		q.consumers[name] = &sync.Mutex{}
		err = client.Do(ctx, client.B().XgroupCreate().Key(key).Group("save").Id("0").Mkstream().Build()).Error()
		if err != nil && !strings.HasPrefix(err.Error(), "BUSYGROUP") {
			cancel()
			client.Close()
			return nil, err
		}
	}
	return q, nil
}

var publishScript = valkey.NewLuaScript(`
local n = tonumber(redis.call('HGET', KEYS[1], 'n') or '0')
local b = tonumber(redis.call('HGET', KEYS[1], 'b') or '0')
local qn = tonumber(redis.call('HGET', KEYS[1], KEYS[2]..':n') or '0')
local qb = tonumber(redis.call('HGET', KEYS[1], KEYS[2]..':b') or '0')
local size = string.len(ARGV[1])
if n >= tonumber(ARGV[5]) or b+size > tonumber(ARGV[6]) or qn >= tonumber(ARGV[7]) or qb+size > tonumber(ARGV[8]) or size > tonumber(ARGV[9]) then return redis.error_reply('QUEUE_FULL') end
redis.call('XADD', KEYS[2], '*', 'body', ARGV[1], 'id', ARGV[2], 'from', ARGV[3], 'sent', ARGV[4])
redis.call('HINCRBY', KEYS[1], 'n', 1)
redis.call('HINCRBY', KEYS[1], 'b', size)
redis.call('HINCRBY', KEYS[1], KEYS[2]..':n', 1)
redis.call('HINCRBY', KEYS[1], KEYS[2]..':b', size)
return 1`)

var consumeScript = valkey.NewLuaScript(`
for i=1,#ARGV,2 do
 if redis.call('XACK', KEYS[2], 'save', ARGV[i]) == 1 then
  redis.call('XDEL', KEYS[2], ARGV[i])
  redis.call('HINCRBY', KEYS[1], 'n', -1)
  redis.call('HINCRBY', KEYS[1], 'b', -tonumber(ARGV[i+1]))
  redis.call('HINCRBY', KEYS[1], KEYS[2]..':n', -1)
  redis.call('HINCRBY', KEYS[1], KEYS[2]..':b', -tonumber(ARGV[i+1]))
 end
end
return 1`)

func (q *valkeyQueue) key(ctx context.Context, name string) (string, error) {
	if q.closed.Load() {
		return "", ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	key, ok := q.keys[name]
	if !ok {
		return "", ErrInbox
	}
	return key, nil
}

func (q *valkeyQueue) Publish(ctx context.Context, name string, m Message) error {
	key, err := q.key(ctx, name)
	if err != nil {
		return err
	}
	if len(m.Body) > q.limits.MessageBytes {
		return ErrFull
	}
	l := q.limits
	args := []string{m.Body, m.ID, m.From, strconv.FormatInt(m.SentAt, 10), strconv.Itoa(l.Messages), strconv.Itoa(l.Bytes), strconv.Itoa(l.InboxMessages), strconv.Itoa(l.InboxBytes), strconv.Itoa(l.MessageBytes)}
	err = publishScript.Exec(ctx, q.client, []string{q.budget, key}, args).Error()
	if err != nil && strings.Contains(err.Error(), "QUEUE_FULL") {
		return ErrFull
	}
	return err
}

func messages(entries []valkey.XRangeEntry) ([]Message, error) {
	batch := make([]Message, len(entries))
	for i, e := range entries {
		sent, err := strconv.ParseInt(e.FieldValues["sent"], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid message timestamp: %w", err)
		}
		batch[i] = Message{ID: e.FieldValues["id"], From: e.FieldValues["from"], Body: e.FieldValues["body"], SentAt: sent}
	}
	return batch, nil
}

func (q *valkeyQueue) Peek(ctx context.Context, name string, max int) ([]Message, error) {
	key, err := q.key(ctx, name)
	if err != nil {
		return nil, err
	}
	if max < 1 {
		return nil, errors.New("batch size must be positive")
	}
	entries, err := q.client.Do(ctx, q.client.B().Xrange().Key(key).Start("-").End("+").Count(int64(max)).Build()).AsXRange()
	if err != nil {
		return nil, err
	}
	return messages(entries)
}

func (q *valkeyQueue) Consume(ctx context.Context, name string, max int, handler func(context.Context, []Message) error) error {
	key, err := q.key(ctx, name)
	if err != nil {
		return err
	}
	if max < 1 || handler == nil {
		return errors.New("positive batch size and handler required")
	}
	gate := q.consumers[name]
	if !gate.TryLock() {
		return ErrBusy
	}
	defer gate.Unlock()
	callCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(q.ctx, cancel)
	defer func() { stop(); cancel() }()
	ctx = callCtx
	result, err := q.client.Do(ctx, q.client.B().Xreadgroup().Group("save", "owner").Count(int64(max)).Streams().Key(key).Id("0").Build()).AsXRead()
	if err != nil && !valkey.IsValkeyNil(err) {
		return err
	}
	entries := result[key]
	if len(entries) == 0 {
		result, err = q.client.Do(ctx, q.client.B().Xreadgroup().Group("save", "owner").Count(int64(max)).Block(0).Streams().Key(key).Id(">").Build()).AsXRead()
		if err != nil {
			return err
		}
		entries = result[key]
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	batch, err := messages(entries)
	if err != nil {
		return err
	}
	args := make([]string, 0, 2*len(entries))
	for i, e := range entries {
		args = append(args, e.ID, strconv.Itoa(len(batch[i].Body)))
	}
	if err := handler(ctx, batch); err != nil {
		return err
	}
	// A saved batch needs bounded finalization even if its caller just canceled.
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return consumeScript.Exec(commitCtx, q.client, []string{q.budget, key}, args).Error()
}

func (q *valkeyQueue) Close() {
	if q.closed.CompareAndSwap(false, true) {
		q.cancel()
		q.client.Close()
	}
}
