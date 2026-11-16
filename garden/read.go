package garden

import (
	"context"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	wire "github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
	valkey "github.com/valkey-io/valkey-go"
)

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
