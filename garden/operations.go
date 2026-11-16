package garden

import (
	"context"

	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	wire "github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/wordid"
)

func (s *Server) operation(ctx context.Context, r wire.Request) (response wire.Response) {
	st := s.store
	st.mu.Lock()
	c, res := s.auth(ctx, r)
	st.mu.Unlock()
	if c == nil {
		return res
	}
	owned, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.Runtime.ctx, cancel)
	defer func() { stop(); cancel() }()
	ctx = owned
	select {
	case c.Runtime.control <- struct{}{}:
		defer func() { <-c.Runtime.control }()
	case <-ctx.Done():
		return wire.Response{Code: wire.Unavailable, Detail: "operation admission interrupted; reconcile sequence"}
	}
	st.mu.Lock()
	c, res = s.auth(ctx, r)
	if c == nil {
		st.mu.Unlock()
		return res
	}
	if r.Kind == "close" {
		err := s.discard(c)
		st.mu.Unlock()
		if err != nil {
			return s.unavailable(err)
		}
		return wire.Response{}
	}
	hash := fingerprint(r)
	if cached, ok := sequenceResult(c, r, hash); ok {
		if r.Sequence == c.Sequence && hash == c.Fingerprint && len(c.Replay) > 0 {
			messages, err := st.payloadMessages(ctx, c.Replay)
			if err != nil {
				st.mu.Unlock()
				return s.unavailable(err)
			}
			cached.Messages = messages
		}
		st.mu.Unlock()
		return cached
	}
	if c.Principal != "" && s.hostOperation(r) {
		res = s.finishLocked(ctx, c, r, hash, wire.Failure(messaging.ErrDenied), s.change())
		st.mu.Unlock()
		return res
	}
	if r.ResolveOnly {
		m := s.change()
		res = s.finishLocked(ctx, c, r, hash, wire.Failure(context.Canceled), m)
		st.mu.Unlock()
		return res
	}
	if channelKind(r.Kind) {
		st.mu.Unlock()
		return s.channelOperation(ctx, c, r, hash)
	}
	a, recipient, ch, op, err := s.validateLocked(ctx, c, r)
	st.mu.Unlock()
	candidate := messaging.Outgoing{Body: string(r.Outgoing.Body), Urgency: r.Outgoing.Urgency}
	if err == nil && (r.Kind == "publish" || r.Kind == "peek" || r.Kind == "begin_consume") {
		err = s.authorize(op)
	}
	if err == nil && r.Kind == "publish" {
		callbacks := s.cfg.Messaging.Callbacks
		if ch != nil {
			st.mu.Lock()
			op = s.channelContext(ctx, a, messaging.PublishOperation, ch)
			st.mu.Unlock()
		}
		defer func() {
			if callbacks.AfterPublish != nil {
				outcomeErr := err
				if response.Code != "" && outcomeErr == nil {
					outcomeErr = response.Error()
				}
				callbacks.AfterPublish(messaging.PublishResultContext{PublishContext: publishContext(op, candidate), Receipt: response.Receipt, Err: outcomeErr})
			}
		}()
		if callbacks.PreparePublish != nil {
			candidate, err = callbacks.PreparePublish(publishContext(op, candidate))
			if err != nil {
				err = fmt.Errorf("prepare publish callback: %w", err)
			}
		}
		if err == nil {
			if candidate.Urgency == messaging.Unspecified {
				candidate.Urgency = s.cfg.Messaging.DefaultUrgency
				if op.Channel != nil {
					candidate.Urgency = op.Channel.Urgency
				}
			}
			if candidate.Urgency > messaging.Normal {
				err = messaging.ErrInvalidArgument
			} else if len(candidate.Body) > s.cfg.Messaging.Limits.MaxMessageBytes {
				err = messaging.ErrTooLarge
			}
		}
		if err == nil {
			err = ctx.Err()
		}
		if err == nil && callbacks.BeforePublish != nil {
			err = callbacks.BeforePublish(publishContext(op, candidate))
			if err != nil {
				err = fmt.Errorf("before publish callback: %w", err)
			}
		}
	}

	st.mu.Lock()
	c, res = s.auth(ctx, r)
	if c == nil {
		st.mu.Unlock()
		err = res.Error()
		return res
	}
	m := s.change()
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil && a != nil && st.agents[a.ID] != a {
		err = messaging.ErrUnregistered
	}
	if err == nil && recipient != nil && st.inboxes[recipient.Inbox] != recipient {
		err = messaging.ErrUnknownQueue
	}
	if err == nil && ch != nil {
		if st.channels[ch.ID] != ch {
			err = messaging.ErrUnknownQueue
		} else if ch.Closing != "" {
			err = messaging.ErrQueueClosing
		}
	}
	if err == nil {
		res, err = s.applyLocked(ctx, c, r, a, recipient, ch, candidate, m)
	}
	if err != nil {
		m = s.change()
		res = wire.Failure(err)
		m.events = append(m.events, messaging.Event{Kind: messaging.Rejected, Operation: op.Operation, AgentID: op.AgentID, RecipientID: op.RecipientID, Queue: op.Queue, Err: err})
	}
	res = s.finishLocked(ctx, c, r, hash, res, m)
	st.mu.Unlock()
	if res.Code == wire.Unavailable {
		err = res.Error()
	}
	s.emitChanges(ctx, m, res)
	return res
}
func (s *Server) unavailable(err error) wire.Response {
	s.fatal(err)
	return wire.Response{Code: wire.Unavailable, Detail: "storage unavailable; reconcile operation after restart"}
}
func (s *Server) authorize(op messaging.OperationContext) error {
	fn := s.cfg.Messaging.Callbacks.Authorize
	if fn == nil {
		return messaging.DefaultAuthorize(op)
	}
	if err := fn(op); err != nil {
		return fmt.Errorf("authorize callback: %w", err)
	}
	return nil
}
func sequenceResult(c *clientState, r wire.Request, hash string) (wire.Response, bool) {
	if r.Sequence == 0 || r.Sequence > wire.MaxSequence {
		return wire.Response{Code: wire.Stale, Detail: "sequence outside supported range"}, true
	}
	if r.Sequence == c.Sequence {
		if hash == c.Fingerprint {
			return c.Result, true
		}
		return wire.Response{Code: wire.Stale, Detail: "sequence content changed"}, true
	}
	if c.Sequence == wire.MaxSequence || r.Sequence != c.Sequence+1 {
		return wire.Response{Code: wire.Stale, Detail: "sequence retired or out of order"}, true
	}
	return wire.Response{}, false
}
func (s *Server) finishLocked(ctx context.Context, c *clientState, r wire.Request, hash string, result wire.Response, m *mutation) wire.Response {
	result = boundedResult(result)
	next := *c
	next.Sequence = r.Sequence
	next.Fingerprint = hash
	next.Result = result
	next.Result.Messages = nil
	next.Replay = nil
	for _, msg := range result.Messages {
		next.Replay = append(next.Replay, msg.ID)
	}
	if err := m.pin(c.Replay, -1); err != nil {
		return s.unavailable(err)
	}
	if err := m.pin(next.Replay, 1); err != nil {
		return s.unavailable(err)
	}
	if err := m.prepare(); err != nil {
		return s.unavailable(err)
	}
	m.commands = append(m.commands, s.store.saveClient(&next))
	if err := s.persist(m.commands); err != nil {
		return s.unavailable(err)
	}
	m.apply()
	c.Sequence = next.Sequence
	c.Fingerprint = next.Fingerprint
	c.Result = next.Result
	c.Replay = next.Replay
	return result
}
func (s *Server) validateLocked(ctx context.Context, c *clientState, r wire.Request) (*agentState, *agentState, *channelState, messaging.OperationContext, error) {
	st := s.store
	op := messaging.OperationContext{Context: ctx, AgentID: string(r.AgentID), Queue: r.Inbox}
	if r.Kind == "reserve_ids" {
		if r.ReserveCount < 1 || r.ReserveCount > wordid.BatchSize {
			return nil, nil, nil, op, messaging.ErrInvalidArgument
		}
		return nil, nil, nil, op, nil
	}
	switch r.Kind {
	case "register":
		op.Operation = messaging.RegisterOperation
	case "unregister":
		op.Operation = messaging.UnregisterOperation
	case "publish":
		op.Operation = messaging.PublishOperation
		op.Queue = r.Queue
	case "peek":
		op.Operation = messaging.PeekOperation
	case "begin_consume", "read_consume", "commit_consume", "abort_consume":
		op.Operation = messaging.ConsumeOperation
	default:
		return nil, nil, nil, op, messaging.ErrUnsupported
	}
	if r.Kind == "register" {
		if len(r.AgentID) == 0 || len(r.AgentID) > messaging.MaxAgentIDBytes {
			return nil, nil, nil, op, messaging.ErrInvalidArgument
		}
		return nil, nil, nil, op, nil
	}
	a := st.agents[string(r.AgentID)]
	if a == nil || a.Client != c.ID || a.Inbox != r.Inbox {
		return nil, nil, nil, op, messaging.ErrUnregistered
	}
	op.RecipientID = a.ID
	var recipient *agentState
	var ch *channelState
	if r.Kind == "publish" {
		recipient, ch = st.inboxes[r.Queue], st.channels[r.Queue]
		if recipient == nil && ch == nil {
			return a, nil, nil, op, messaging.ErrUnknownQueue
		}
		if ch != nil {
			op = s.channelContext(ctx, a, messaging.PublishOperation, ch)
			if ch.Closing != "" {
				return a, nil, ch, op, messaging.ErrQueueClosing
			}
		} else {
			op.RecipientID = recipient.ID
		}
		if r.Outgoing.Urgency > messaging.Normal {
			return a, recipient, ch, op, messaging.ErrInvalidArgument
		}
		if len(r.Outgoing.Body) > s.cfg.Messaging.Limits.MaxMessageBytes {
			return a, recipient, ch, op, messaging.ErrTooLarge
		}
	}
	if r.Kind == "peek" || r.Kind == "begin_consume" || r.Kind == "read_consume" {
		if r.Read.MaxMessages < 1 || r.Read.MaxBytes < 1 {
			return a, recipient, ch, op, messaging.ErrInvalidArgument
		}
	}
	if r.Kind == "begin_consume" || r.Kind == "read_consume" || r.Kind == "commit_consume" || r.Kind == "abort_consume" {
		if r.Token == "" || len(r.Token) > 128 {
			return a, recipient, ch, op, messaging.ErrInvalidArgument
		}
	}
	return a, recipient, ch, op, nil
}
func (s *Server) applyLocked(ctx context.Context, c *clientState, r wire.Request, a, recipient *agentState, ch *channelState, out messaging.Outgoing, m *mutation) (wire.Response, error) {
	st, l := s.store, s.cfg.Messaging.Limits
	result := wire.Response{}
	switch r.Kind {
	case "reserve_ids":
		ids, err := m.reserveIDs(r.ReserveCount)
		if err != nil {
			return result, err
		}
		result.IDs = ids
	case "register":
		if st.agents[string(r.AgentID)] != nil {
			return result, messaging.ErrDuplicateAgent
		}
		if len(st.agents) >= l.MaxAgents {
			return result, messaging.ErrFull
		}
		ids, err := m.reserveIDs(1)
		if err != nil {
			return result, err
		}
		created := &agentState{ID: string(r.AgentID), Inbox: messaging.QueueID(wordid.Prefix("inbox", ids[0])), Client: c.ID}
		m.agents[created.ID] = created
		result.Inbox = created.Inbox
		m.events = append(m.events, messaging.Event{Kind: messaging.Registered, Operation: messaging.RegisterOperation, AgentID: created.ID, RecipientID: created.ID, Queue: created.Inbox, Count: 1})
	case "unregister":
		if a.Token != "" {
			return result, messaging.ErrBusy
		}
		if err := m.removeAgent(ctx, a); err != nil {
			return result, err
		}
		m.events = append(m.events, messaging.Event{Kind: messaging.Unregistered, Operation: messaging.UnregisterOperation, AgentID: a.ID, RecipientID: a.ID, Queue: a.Inbox, Count: a.Count, Bytes: a.Bytes})
	case "publish":
		size := len(out.Body)
		var recipients []*agentState
		if ch == nil {
			recipients = []*agentState{recipient}
		} else {
			for id := range ch.Members {
				member := st.inboxes[id]
				if member != nil && (member != a || ch.Echo) {
					recipients = append(recipients, member)
				}
			}
		}
		n := len(recipients)
		if n == 0 {
			return result, messaging.ErrNoRecipients
		}
		if n > l.MaxPendingMessages-st.count || (size > 0 && n > (l.MaxPendingBytes-st.bytes)/size) {
			return result, messaging.ErrFull
		}
		for _, to := range recipients {
			if to.Count >= l.MaxInboxMessages || size > l.MaxInboxBytes-to.Bytes {
				return result, messaging.ErrFull
			}
		}
		ids, err := m.reserveIDs(1)
		if err != nil {
			return result, err
		}
		id := messaging.MessageID(wordid.Prefix("message", ids[0]))
		p := &payloadState{ID: id, From: []byte(a.ID), Queue: r.Queue, Urgency: out.Urgency, Size: size, Deliveries: n}
		m.payloads[id] = p
		m.commands = append(m.commands, []string{"HSET", st.prefix + "bodies", string(id), base64.StdEncoding.EncodeToString([]byte(out.Body))})
		for _, to := range recipients {
			next := m.agent(to)
			next.Count++
			next.Bytes += size
			m.commands = append(m.commands, []string{"XADD", st.stream(to, int(out.Urgency-messaging.Urgent)), "*", "id", string(id)})
			m.messages[to.Inbox] = true
		}
		m.count += n
		m.bytes += size * n
		result.Receipt = messaging.Receipt{MessageID: id, Queue: r.Queue, Recipients: n}
		e := messaging.Event{Kind: messaging.Published, Operation: messaging.PublishOperation, AgentID: a.ID, Queue: r.Queue, MessageID: id, Count: n, Bytes: size * n}
		if recipient != nil {
			e.RecipientID = recipient.ID
		}
		m.events = append(m.events, e)
	case "peek":
		messages, _, err := st.batch(ctx, a, r.Read, s.cfg, false)
		if err != nil {
			return result, err
		}
		result.Messages = messages
		m.events = append(m.events, messaging.Event{Kind: messaging.Inspected, Operation: messaging.PeekOperation, AgentID: a.ID, RecipientID: a.ID, Queue: a.Inbox, Count: len(messages), Bytes: bodyBytes(messages)})
	case "begin_consume", "read_consume":
		if r.Kind == "begin_consume" && a.Token != "" || r.Kind == "read_consume" && a.Token != r.Token {
			return result, messaging.ErrBusy
		}
		var refs []reservation
		var err error
		if len(a.Reserved) > 0 {
			result.Messages, err = st.reservedBatch(ctx, a)
			refs = a.Reserved
		} else {
			result.Messages, refs, err = st.batch(ctx, a, r.Read, s.cfg, true)
		}
		if err != nil {
			return result, err
		}
		if r.Kind == "begin_consume" && !r.Read.Wait && len(result.Messages) == 0 {
			return result, nil
		}
		next := m.agent(a)
		next.Token = r.Token
		next.Reserved = refs
	case "commit_consume", "abort_consume":
		if a.Token == "" && r.Kind == "abort_consume" {
			return result, nil
		}
		if a.Token != r.Token {
			return result, messaging.ErrBusy
		}
		e := messaging.Event{Operation: messaging.ConsumeOperation, AgentID: a.ID, RecipientID: a.ID, Queue: a.Inbox}
		if r.Kind == "commit_consume" {
			for _, ref := range a.Reserved {
				if err := m.removeRef(a, ref, true); err != nil {
					return result, err
				}
				m.wakeChannel(ref.Queue)
				e.Bytes += ref.Bytes
			}
			e.Count = len(a.Reserved)
			e.Kind = messaging.Consumed
			result.Count = e.Count
			m.events = append(m.events, e)
		} else {
			for _, ref := range a.Reserved {
				m.wakeChannel(ref.Queue)
			}
			if r.Failure != "" {
				e.Kind = messaging.ConsumeFailed
				e.Err = errors.New(r.Failure)
				e.Count = len(a.Reserved)
				for _, ref := range a.Reserved {
					e.Bytes += ref.Bytes
				}
				m.events = append(m.events, e)
			}
		}
		next := m.agent(a)
		next.Token = ""
		next.Reserved = nil
	}
	return result, nil
}
func (s *Server) emit(ctx context.Context, event messaging.Event) {
	if fn := s.cfg.Messaging.Callbacks.OnEvent; fn != nil {
		fn(messaging.EventContext{Context: ctx, Event: event})
	}
}
func (s *Server) emitChanges(ctx context.Context, m *mutation, r wire.Response) {
	if r.Code == wire.Unavailable {
		return
	}
	for _, e := range m.events {
		s.emit(ctx, e)
	}
}
func bodyBytes(messages []wire.Message) int {
	n := 0
	for _, m := range messages {
		n += len(m.Body)
	}
	return n
}
func boundedResult(result wire.Response) wire.Response {
	if len(result.Detail) > 4096 {
		result.Detail = strings.Clone(result.Detail[:4096])
	}
	return result
}

// publishContext isolates each callback's mutable channel metadata.
func publishContext(op messaging.OperationContext, out messaging.Outgoing) messaging.PublishContext {
	if op.Channel != nil {
		channel := *op.Channel
		op.Channel = &channel
	}
	return messaging.PublishContext{OperationContext: op, Outgoing: out}
}
