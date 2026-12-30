package broker

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	wire "github.com/tfukaza/zenloop/code/internal/brokerwire"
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

func (c *channelState) info() messaging.ChannelInfo {
	return messaging.ChannelInfo{ID: c.ID, Name: c.Name, OwnerID: string(c.Owner), Urgency: c.Urgency, Echo: c.Echo, Subscribers: len(c.Members), Closing: c.Closing != ""}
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

// mutation stages one durable transition. Maps contain owned copies until commit;
// payload deltas are combined before zero-reference bodies are removed.
type mutation struct {
	server       *Server
	commands     [][]string
	agents       map[string]*agentState
	channels     map[messaging.QueueID]*channelState
	payloads     map[messaging.MessageID]*payloadState
	pending      map[string]*pendingState
	messages     map[messaging.QueueID]bool
	lifecycle    map[string]bool
	events       []messaging.Event
	count, bytes int
}

func (s *Server) change() *mutation {
	return &mutation{server: s, agents: make(map[string]*agentState), channels: make(map[messaging.QueueID]*channelState), payloads: make(map[messaging.MessageID]*payloadState), pending: make(map[string]*pendingState), messages: make(map[messaging.QueueID]bool), lifecycle: make(map[string]bool)}
}
func (m *mutation) agent(a *agentState) *agentState {
	if next, ok := m.agents[a.ID]; ok {
		return next
	}
	next := *a
	next.Reserved = append([]reservation(nil), a.Reserved...)
	m.agents[a.ID] = &next
	return &next
}
func (m *mutation) channel(c *channelState) *channelState {
	if next, ok := m.channels[c.ID]; ok {
		return next
	}
	next := *c
	next.Members = make(map[messaging.QueueID]bool, len(c.Members))
	for id := range c.Members {
		next.Members[id] = true
	}
	m.channels[c.ID] = &next
	return &next
}
func (m *mutation) intent(p *pendingState) *pendingState {
	if next, ok := m.pending[p.Token]; ok {
		return next
	}
	next := *p
	m.pending[p.Token] = &next
	return &next
}
func (m *mutation) payload(id messaging.MessageID) (*payloadState, error) {
	if next, ok := m.payloads[id]; ok {
		if next == nil {
			return nil, fmt.Errorf("payload removed within transition")
		}
		return next, nil
	}
	old := m.server.store.payloads[id]
	if old == nil {
		return nil, fmt.Errorf("missing payload %s", id)
	}
	next := *old
	m.payloads[id] = &next
	return &next, nil
}
func (m *mutation) pin(ids []messaging.MessageID, delta int) error {
	for _, id := range ids {
		p, err := m.payload(id)
		if err != nil {
			return err
		}
		p.Pins += delta
	}
	return nil
}
func (m *mutation) removeRef(a *agentState, r reservation, deleteEntry bool) error {
	p, err := m.payload(r.Message)
	if err != nil {
		return err
	}
	p.Deliveries--
	next := m.agent(a)
	next.Count--
	next.Bytes -= r.Bytes
	m.count--
	m.bytes -= r.Bytes
	if deleteEntry {
		m.commands = append(m.commands, []string{"XDEL", m.server.store.stream(a, r.Lane), r.ID})
	}
	return nil
}
func (m *mutation) wakeChannel(id messaging.QueueID) {
	for _, p := range m.server.store.pending {
		if p.Queue == id {
			m.lifecycle[p.Client] = true
		}
	}
}
func (m *mutation) wakeMembers(c *channelState) {
	for inbox := range c.Members {
		if a := m.server.store.inboxes[inbox]; a != nil {
			m.messages[a.Inbox] = true
		}
	}
}
func (m *mutation) reopen(p *pendingState) {
	c := m.server.store.channels[p.Queue]
	if staged, ok := m.channels[p.Queue]; ok {
		c = staged
	}
	if c != nil && c.Closing == p.Token {
		next := m.channel(c)
		next.Closing = ""
		m.wakeMembers(c)
		m.events = append(m.events, messaging.Event{Kind: messaging.ChannelReopened, Operation: messaging.DeleteChannelOperation, AgentID: string(p.AgentID), Queue: p.Queue})
	}
}
func (m *mutation) removeAgent(ctx context.Context, a *agentState) error {
	st := m.server.store
	refs, err := st.allRefs(ctx, a)
	if err != nil {
		return err
	}
	for _, r := range refs {
		if err = m.removeRef(a, r, false); err != nil {
			return err
		}
		m.wakeChannel(r.Queue)
	}
	for _, c := range st.channels {
		if c.Members[a.Inbox] {
			delete(m.channel(c).Members, a.Inbox)
		}
	}
	for _, p := range st.pending {
		if p.Inbox == a.Inbox {
			m.reopen(p)
			next := m.intent(p)
			next.Failure = wire.Failure(messaging.ErrUnregistered)
			m.lifecycle[p.Client] = true
		}
	}
	m.commands = append(m.commands, []string{"DEL", st.stream(a, 0), st.stream(a, 1)})
	m.agents[a.ID] = nil
	return nil
}
func (m *mutation) dropChannel(ctx context.Context, c *channelState, only *agentState) (int, int, error) {
	count, bytes := 0, 0
	for inbox := range c.Members {
		a := m.server.store.inboxes[inbox]
		if a == nil || only != nil && a != only {
			continue
		}
		refs, err := m.server.store.allRefs(ctx, a)
		if err != nil {
			return 0, 0, err
		}
		for _, r := range refs {
			if r.Queue != c.ID {
				continue
			}
			if err = m.removeRef(a, r, true); err != nil {
				return 0, 0, err
			}
			count++
			bytes += r.Bytes
		}
		m.messages[a.Inbox] = true
	}
	return count, bytes, nil
}
func (m *mutation) prepare() error {
	st := m.server.store
	if st.count+m.count < 0 || st.bytes+m.bytes < 0 {
		return fmt.Errorf("negative pending accounting")
	}
	for id, a := range m.agents {
		if a != nil && (a.Count < 0 || a.Bytes < 0) {
			return fmt.Errorf("negative inbox accounting")
		}
		if a == nil {
			m.commands = append(m.commands, []string{"HDEL", st.prefix + "agents", st.agentField(id)})
		} else {
			m.commands = append(m.commands, st.saveAgent(a))
		}
	}
	for id, c := range m.channels {
		if c == nil {
			m.commands = append(m.commands, []string{"HDEL", st.prefix + "channels", string(id)}, []string{"HDEL", st.prefix + "closing", string(id)})
		} else {
			m.commands = append(m.commands, st.save("channels", string(id), c))
			if c.Closing != "" {
				m.commands = append(m.commands, []string{"HSET", st.prefix + "closing", string(id), c.Closing})
			} else {
				m.commands = append(m.commands, []string{"HDEL", st.prefix + "closing", string(id)})
			}
		}
	}
	for id, p := range m.payloads {
		if p.Deliveries < 0 || p.Pins < 0 {
			return fmt.Errorf("negative payload reference count")
		}
		if p.Deliveries == 0 && p.Pins == 0 {
			m.payloads[id] = nil
			m.commands = append(m.commands, []string{"HDEL", st.prefix + "payloads", string(id)}, []string{"HDEL", st.prefix + "bodies", string(id)})
		} else {
			m.commands = append(m.commands, st.save("payloads", string(id), p))
		}
	}
	for token, p := range m.pending {
		if p == nil {
			m.commands = append(m.commands, []string{"HDEL", st.prefix + "pending", token})
		} else {
			m.commands = append(m.commands, st.save("pending", token, p))
		}
	}
	return nil
}
func (m *mutation) apply() {
	st := m.server.store
	for id, a := range m.agents {
		old := st.agents[id]
		if a == nil {
			if old != nil {
				if client := st.clients[old.Client]; client != nil {
					delete(client.Runtime.inboxes, old.Inbox)
				}
				delete(st.inboxes, old.Inbox)
			}
			delete(st.agents, id)
		} else if old != nil {
			*old = *a
		} else {
			st.agents[id] = a
			st.inboxes[a.Inbox] = a
		}
	}
	for id, c := range m.channels {
		old := st.channels[id]
		if c == nil {
			if old != nil {
				delete(st.names, old.Name)
			}
			delete(st.channels, id)
		} else if old != nil {
			*old = *c
		} else {
			st.channels[id] = c
			st.names[c.Name] = c
		}
	}
	for id, p := range m.payloads {
		if p == nil {
			delete(st.payloads, id)
		} else {
			st.payloads[id] = p
		}
	}
	for id, p := range m.pending {
		if p == nil {
			delete(st.pending, id)
		} else {
			st.pending[id] = p
		}
	}
	st.count += m.count
	st.bytes += m.bytes
	for inbox := range m.messages {
		m.server.wakeLocked(inbox)
	}
	for client := range m.lifecycle {
		m.server.lifecycleLocked(client)
	}
}

// reserveIDs stages durable counter advances alongside the operation's response.
// The generator may burn numbers before commit; a failed commit fences the server.
func (m *mutation) reserveIDs(count int) ([]string, error) {
	ids, err := m.server.store.ids.Reserve(count)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		split := strings.LastIndexByte(id, '-')
		m.commands = append(m.commands, []string{"HSET", m.server.store.prefix + "wordids", id[:split], id[split+1:]})
	}
	return ids, nil
}

// Selection checks metadata budgets and fences before fetching any body.
var selectEntries = valkey.NewLuaScript(`
local limit=tonumber(ARGV[1])
local budget=tonumber(ARGV[2])
local lanes=tonumber(ARGV[3])
local consuming=ARGV[4]=='1'
local selected={}
local used=0
for lane=1,lanes do
 local start='-'
 while #selected<limit do
  local entries=redis.call('XRANGE',KEYS[lane],start,'+','COUNT',1)
  if #entries==0 then break end
  local entry=entries[1]
  local id=entry[2][2]
  local raw=redis.call('HGET',KEYS[3],id)
  if not raw then return redis.error_reply('missing payload metadata') end
  local p=cjson.decode(raw)
  if consuming and redis.call('HEXISTS',KEYS[5],p.Queue)==1 then return selected end
  if p.Size>budget-used then
   if #selected==0 then return redis.error_reply('BATCH_TOO_SMALL') end
   return selected
  end
  local body=redis.call('HGET',KEYS[4],id)
  if not body then return redis.error_reply('missing payload body') end
  table.insert(selected,{entry[1],{'lane',tostring(lane),'id',id,'body',body}})
  used=used+p.Size
  start='('..entry[1]
 end
end
return selected`)

func (s *store) batch(ctx context.Context, a *agentState, opts messaging.ReadOptions, cfg Config, consuming bool) ([]wire.Message, []reservation, error) {
	if a.Count == 0 {
		return nil, nil, nil
	}
	lanes := "2"
	if opts.UrgentOnly {
		lanes = "1"
	}
	consume := "0"
	if consuming {
		consume = "1"
	}
	entries, err := selectEntries.Exec(ctx, s.client, []string{s.stream(a, 0), s.stream(a, 1), s.prefix + "payloads", s.prefix + "bodies", s.prefix + "closing"}, []string{strconv.Itoa(min(opts.MaxMessages, cfg.MaxReadMessages)), strconv.Itoa(min(opts.MaxBytes, cfg.MaxReadBytes)), lanes, consume}).AsXRange()
	if err != nil {
		if strings.Contains(err.Error(), "BATCH_TOO_SMALL") {
			err = messaging.ErrBatchTooSmall
		}
		return nil, nil, err
	}
	messages := make([]wire.Message, 0, len(entries))
	refs := make([]reservation, 0, len(entries))
	for _, entry := range entries {
		lane, e := strconv.Atoi(entry.FieldValues["lane"])
		if e != nil || lane < 1 || lane > 2 {
			return nil, nil, fmt.Errorf("invalid selected lane")
		}
		id := messaging.MessageID(entry.FieldValues["id"])
		p := s.payloads[id]
		if p == nil {
			return nil, nil, fmt.Errorf("missing selected payload")
		}
		body, e := base64.StdEncoding.DecodeString(entry.FieldValues["body"])
		if e != nil || len(body) != p.Size {
			return nil, nil, fmt.Errorf("invalid selected payload body")
		}
		messages = append(messages, wire.Message{ID: id, From: p.From, Queue: p.Queue, Body: body, Urgency: p.Urgency})
		refs = append(refs, reservation{Lane: lane - 1, ID: entry.ID, Message: id, Queue: p.Queue, Bytes: p.Size})
	}
	return messages, refs, nil
}
func (s *store) payloadMessages(ctx context.Context, ids []messaging.MessageID) ([]wire.Message, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	fields := make([]string, len(ids))
	for i, id := range ids {
		fields[i] = string(id)
		if s.payloads[id] == nil {
			return nil, fmt.Errorf("missing replay payload metadata")
		}
	}
	values, err := s.client.Do(ctx, s.client.B().Hmget().Key(s.prefix+"bodies").Field(fields...).Build()).AsStrSlice()
	if err != nil {
		return nil, err
	}
	messages := make([]wire.Message, len(ids))
	for i, id := range ids {
		p := s.payloads[id]
		body, err := base64.StdEncoding.DecodeString(values[i])
		if err != nil || len(body) != p.Size {
			return nil, fmt.Errorf("invalid replay payload body")
		}
		messages[i] = wire.Message{ID: id, From: p.From, Queue: p.Queue, Body: body, Urgency: p.Urgency}
	}
	return messages, nil
}
func (s *store) reservedBatch(ctx context.Context, a *agentState) ([]wire.Message, error) {
	ids := make([]messaging.MessageID, len(a.Reserved))
	for i, r := range a.Reserved {
		ids[i] = r.Message
	}
	return s.payloadMessages(ctx, ids)
}
func (s *store) allRefs(ctx context.Context, a *agentState) ([]reservation, error) {
	if a.Count == 0 {
		return nil, nil
	}
	refs := make([]reservation, 0, a.Count)
	for lane := range 2 {
		entries, err := s.client.Do(ctx, s.client.B().Xrange().Key(s.stream(a, lane)).Start("-").End("+").Build()).AsXRange()
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			id := messaging.MessageID(entry.FieldValues["id"])
			p := s.payloads[id]
			if p == nil {
				return nil, fmt.Errorf("missing queued payload")
			}
			refs = append(refs, reservation{Lane: lane, ID: entry.ID, Message: id, Queue: p.Queue, Bytes: p.Size})
		}
	}
	return refs, nil
}
func reserves(a *agentState, id messaging.QueueID) bool {
	for _, r := range a.Reserved {
		if r.Queue == id {
			return true
		}
	}
	return false
}
