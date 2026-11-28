package broker

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"time"

	wire "github.com/tfukaza/zenloop/internal/brokerwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/wordid"
	valkey "github.com/valkey-io/valkey-go"
)

type clientState struct {
	Principal   string
	ID          string
	Secret      string
	Expires     int64 `json:"-"`
	Sequence    uint64
	Fingerprint string
	Result      wire.Response
	Replay      []messaging.MessageID
	Runtime     *clientRuntime `json:"-"`
}

// clientRuntime retains transient arrival generations only for live inboxes.
// Each notification stream owns an independent cursor over those generations.
type clientRuntime struct {
	ctx       context.Context
	cancel    context.CancelFunc
	control   chan struct{}
	changed   chan struct{}
	lifecycle chan struct{}
	arrival   uint64
	inboxes   map[messaging.QueueID]uint64
}

func runtimeState(parent context.Context) *clientRuntime {
	ctx, cancel := context.WithCancel(parent)
	return &clientRuntime{ctx: ctx, cancel: cancel, control: make(chan struct{}, 1), changed: make(chan struct{}), lifecycle: make(chan struct{})}
}

type reservation struct {
	Lane    int
	ID      string
	Message messaging.MessageID
	Queue   messaging.QueueID
	Bytes   int
}
type agentState struct {
	ID           string `json:"-"`
	Identity     []byte
	Inbox        messaging.QueueID
	Client       string
	Count, Bytes int
	Token        string
	Reserved     []reservation
}

func (a *agentState) serial() string {
	copy := *a
	copy.Identity = []byte(a.ID)
	b, _ := json.Marshal(copy)
	return string(b)
}

type payloadState struct {
	ID               messaging.MessageID
	From             []byte
	Queue            messaging.QueueID
	Urgency          messaging.Urgency
	Size             int
	Deliveries, Pins int
}

type channelState struct {
	ID         messaging.QueueID
	Name       string
	Owner      []byte
	OwnerInbox messaging.QueueID
	Urgency    messaging.Urgency
	Echo       bool
	Closing    string
	Members    map[messaging.QueueID]bool
}

func (c *channelState) info() messaging.QueueInfo {
	return messaging.QueueInfo{ID: c.ID, Name: c.Name, OwnerID: string(c.Owner), Urgency: c.Urgency, Echo: c.Echo, Subscribers: len(c.Members), Closing: c.Closing != ""}
}

type pendingState struct {
	Token, Client, Kind string
	AgentID             []byte
	Inbox, Queue        messaging.QueueID
	Discard, Fenced     bool
	Failure             wire.Response
}

type store struct {
	ids          *wordid.Generator
	mu           sync.Mutex
	client       valkey.Client
	prefix       string
	clients      map[string]*clientState
	agents       map[string]*agentState
	inboxes      map[messaging.QueueID]*agentState
	channels     map[messaging.QueueID]*channelState
	names        map[string]*channelState
	payloads     map[messaging.MessageID]*payloadState
	pending      map[string]*pendingState
	count, bytes int
}

// All commands are prepared from validated private state before this script.
// Types are checked first so a wrong key cannot leave an earlier command applied.
var transaction = valkey.NewLuaScript(`
local commands=cjson.decode(ARGV[1])
for _,cmd in ipairs(commands) do
 local name=cmd[1]
 local expected=nil
 if name=='HSET' or name=='HDEL' then expected='hash'
 elseif name=='XADD' or name=='XDEL' then expected='stream'
 elseif name=='SET' then expected='string'
 elseif name~='DEL' then return redis.error_reply('invalid internal command') end
 if expected then
  local actual=redis.call('TYPE',cmd[2]).ok
  if actual~='none' and actual~=expected then return redis.error_reply('invalid internal key type') end
 end
end
for _,cmd in ipairs(commands) do redis.call(unpack(cmd)) end
return 1`)

const storeKeyPrefix = "zlc-broker:"

func loadStore(ctx context.Context, p *valkeyProcess, cfg Config) (*store, error) {
	s := &store{client: p.client, prefix: storeKeyPrefix + "{" + cfg.Namespace + "}:", clients: make(map[string]*clientState), agents: make(map[string]*agentState), inboxes: make(map[messaging.QueueID]*agentState), channels: make(map[messaging.QueueID]*channelState), names: make(map[string]*channelState), payloads: make(map[messaging.MessageID]*payloadState), pending: make(map[string]*pendingState)}
	contract := struct {
		Version                                 int
		Namespace                               string
		Limits                                  messaging.Limits
		Urgency, ChannelUrgency                 messaging.Urgency
		ChannelEcho                             bool
		MaxClients, MaxPendingChannelOperations int
		Heartbeat, Lease                        time.Duration
		ReadMessages, ReadBytes                 int
	}{wire.ProtocolVersion, cfg.Namespace, cfg.Messaging.Limits, cfg.Messaging.DefaultUrgency, cfg.Messaging.DefaultChannelUrgency, cfg.Messaging.DefaultChannelEcho, cfg.MaxClients, cfg.MaxPendingChannelOperations, cfg.HeartbeatInterval, cfg.LeaseDuration, cfg.MaxReadMessages, cfg.MaxReadBytes}
	encoded, _ := json.Marshal(contract)
	const contractKey = storeKeyPrefix + "contract"
	old, err := s.client.Do(ctx, s.client.B().Get().Key(contractKey).Build()).ToString()
	if valkey.IsValkeyNil(err) {
		keys, sizeErr := s.client.Do(ctx, s.client.B().Dbsize().Build()).AsInt64()
		if sizeErr != nil {
			return nil, sizeErr
		}
		if keys != 0 {
			return nil, fmt.Errorf("unrecognized zlc-broker store; use a fresh data directory")
		}
		err = s.commit(ctx, [][]string{{"SET", contractKey, string(encoded)}})
	} else if err == nil && old != string(encoded) {
		return nil, fmt.Errorf("incompatible zlc-broker store or configuration")
	}
	if err != nil {
		return nil, err
	}
	rawCounters, err := s.hash(ctx, "wordids")
	if err != nil {
		return nil, err
	}
	counters := make(map[string]uint64, len(rawCounters))
	for base, raw := range rawCounters {
		n, parseErr := strconv.ParseUint(raw, 10, 64)
		if parseErr != nil {
			return nil, fmt.Errorf("invalid persisted word ID counter: %w", parseErr)
		}
		counters[base] = n
	}
	s.ids, err = wordid.NewGenerator(counters)
	if err != nil {
		return nil, err
	}
	leases, err := s.hash(ctx, "leases")
	if err != nil {
		return nil, err
	}
	clients, err := s.hash(ctx, "clients")
	if err != nil {
		return nil, err
	}
	for id, raw := range clients {
		var c clientState
		if err = json.Unmarshal([]byte(raw), &c); err != nil {
			return nil, err
		}
		if c.ID != id || c.Secret == "" || c.Sequence > wire.MaxSequence || len(c.Result.Messages) != 0 {
			return nil, fmt.Errorf("invalid persisted client")
		}
		c.Expires, err = strconv.ParseInt(leases[id], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid persisted lease: %w", err)
		}
		c.Runtime = runtimeState(ctx)
		s.clients[id] = &c
	}
	agents, err := s.hash(ctx, "agents")
	if err != nil {
		return nil, err
	}
	for _, raw := range agents {
		var a agentState
		if err = json.Unmarshal([]byte(raw), &a); err != nil {
			return nil, err
		}
		a.ID = string(a.Identity)
		a.Identity = nil
		if s.clients[a.Client] == nil || a.Inbox == "" || a.Count < 0 || a.Bytes < 0 {
			return nil, fmt.Errorf("invalid persisted agent")
		}
		s.agents[a.ID] = &a
		s.inboxes[a.Inbox] = &a
		s.count += a.Count
		s.bytes += a.Bytes
	}
	channels, err := s.hash(ctx, "channels")
	if err != nil {
		return nil, err
	}
	for id, raw := range channels {
		var c channelState
		if err = json.Unmarshal([]byte(raw), &c); err != nil {
			return nil, err
		}
		if string(c.ID) != id || c.Name == "" || c.Members == nil {
			return nil, fmt.Errorf("invalid persisted channel")
		}
		s.channels[c.ID] = &c
		s.names[c.Name] = &c
	}
	payloads, err := s.hash(ctx, "payloads")
	if err != nil {
		return nil, err
	}
	for id, raw := range payloads {
		var p payloadState
		if err = json.Unmarshal([]byte(raw), &p); err != nil {
			return nil, err
		}
		if string(p.ID) != id || p.Size < 0 || p.Deliveries < 0 || p.Pins < 0 || p.Deliveries+p.Pins <= 0 {
			return nil, fmt.Errorf("invalid persisted payload")
		}
		s.payloads[p.ID] = &p
	}
	pending, err := s.hash(ctx, "pending")
	if err != nil {
		return nil, err
	}
	for token, raw := range pending {
		var op pendingState
		if err = json.Unmarshal([]byte(raw), &op); err != nil {
			return nil, err
		}
		if op.Token != token || s.clients[op.Client] == nil {
			return nil, fmt.Errorf("invalid persisted lifecycle operation")
		}
		s.pending[token] = &op
	}
	if len(s.clients) > cfg.MaxClients || len(s.agents) > cfg.Messaging.Limits.MaxAgents || len(s.channels) > cfg.Messaging.Limits.MaxChannels || len(s.pending) > cfg.MaxPendingChannelOperations {
		return nil, fmt.Errorf("persisted state exceeds configured limits")
	}
	return s, nil
}
func (s *store) hash(ctx context.Context, name string) (map[string]string, error) {
	return s.client.Do(ctx, s.client.B().Hgetall().Key(s.prefix+name).Build()).AsStrMap()
}
func (s *store) commit(ctx context.Context, commands [][]string) error {
	if len(commands) == 0 {
		return nil
	}
	data, err := json.Marshal(commands)
	if err != nil {
		return err
	}
	return transaction.Exec(ctx, s.client, nil, []string{string(data)}).Error()
}
func (s *store) agentField(id string) string { return base64.StdEncoding.EncodeToString([]byte(id)) }
func (s *store) saveAgent(a *agentState) []string {
	return []string{"HSET", s.prefix + "agents", s.agentField(a.ID), a.serial()}
}
func (s *store) stream(a *agentState, lane int) string {
	return s.prefix + "q:" + string(a.Inbox) + ":" + strconv.Itoa(lane)
}
func (s *store) saveClient(c *clientState) []string { return s.save("clients", c.ID, c) }
func (s *store) saveLease(c *clientState) []string {
	return []string{"HSET", s.prefix + "leases", c.ID, strconv.FormatInt(c.Expires, 10)}
}
func (s *store) save(name, key string, value any) []string {
	raw, _ := json.Marshal(value)
	return []string{"HSET", s.prefix + name, key, string(raw)}
}
func fingerprint(r wire.Request) string {
	r.ResolveOnly = false
	raw, _ := json.Marshal(r)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
