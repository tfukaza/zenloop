package garden

import (
	"context"

	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	wire "github.com/tfukaza/zenloop/internal/messagingwire"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/wordid"
)

func channelKind(kind string) bool {
	switch kind {
	case "subscribe", "queues", "host_queues", "begin_unsubscribe", "begin_delete", "begin_host_delete", "finish_channel", "cancel_channel":
		return true
	}
	return false
}
func (s *Server) channelContext(ctx context.Context, a *agentState, kind messaging.Operation, c *channelState) messaging.OperationContext {
	info := c.info()
	op := messaging.OperationContext{Context: ctx, Operation: kind, Queue: c.ID, Channel: &info}
	if a != nil {
		op.AgentID = a.ID
		op.IsOwner = a.Inbox == c.OwnerInbox
	}
	return op
}
func (s *Server) boundAgent(c *clientState, r wire.Request) (*agentState, error) {
	a := s.store.agents[string(r.AgentID)]
	if a == nil || a.Inbox != r.Inbox || a.Client != c.ID {
		return nil, messaging.ErrUnregistered
	}
	return a, nil
}
func compatible(c *channelState, opts messaging.ChannelOptions) bool {
	return (opts.Urgency == messaging.Unspecified || opts.Urgency == c.Urgency) && (opts.Echo == nil || *opts.Echo == c.Echo)
}
func (s *Server) channelOperation(ctx context.Context, client *clientState, r wire.Request, hash string) wire.Response {
	switch r.Kind {
	case "subscribe":
		return s.subscribe(ctx, client, r, hash)
	case "queues", "host_queues":
		return s.queues(ctx, client, r, hash)
	case "begin_unsubscribe", "begin_delete", "begin_host_delete":
		return s.beginRemoval(ctx, client, r, hash)
	default:
		return s.finishRemovalRequest(ctx, client, r, hash)
	}
}
func (s *Server) completeChannel(ctx context.Context, client *clientState, r wire.Request, hash string, result wire.Response, m *mutation, err error) wire.Response {
	if err != nil {
		operation := channelOperationName(r.Kind)
		if p := s.store.pending[r.Token]; p != nil && p.Client == client.ID && p.Inbox == r.Inbox && p.Queue == r.Queue && string(p.AgentID) == string(r.AgentID) {
			operation = channelOperationName(p.Kind)
		}
		m = s.change()
		if p := s.store.pending[r.Token]; (r.Kind == "finish_channel" || r.Kind == "cancel_channel") && p != nil && p.Client == client.ID && string(p.AgentID) == string(r.AgentID) && p.Inbox == r.Inbox && p.Queue == r.Queue && !errors.Is(err, messaging.ErrDenied) {
			m.reopen(p)
			m.pending[p.Token] = nil
			m.wakeChannel(p.Queue)
		}
		result = wire.Failure(err)
		m.events = append(m.events, messaging.Event{Kind: messaging.Rejected, Operation: operation, AgentID: string(r.AgentID), Queue: r.Queue, Err: err})
	}
	result = s.finishLocked(ctx, client, r, hash, result, m)
	s.store.mu.Unlock()
	s.emitChanges(ctx, m, result)
	return result
}
func channelOperationName(kind string) messaging.Operation {
	switch kind {
	case "subscribe":
		return messaging.SubscribeOperation
	case "queues", "host_queues":
		return messaging.QueuesOperation
	case "begin_unsubscribe":
		return messaging.UnsubscribeOperation
	default:
		return messaging.DeleteQueueOperation
	}
}
func (s *Server) subscribe(ctx context.Context, client *clientState, r wire.Request, hash string) wire.Response {
	opts := messaging.ChannelOptions{}
	if r.Options != nil {
		opts = *r.Options
		if opts.Echo != nil {
			echo := *opts.Echo
			opts.Echo = &echo
		}
	}
	for {
		st := s.store
		st.mu.Lock()
		client, res := s.auth(ctx, r)
		if client == nil {
			st.mu.Unlock()
			return res
		}
		a, err := s.boundAgent(client, r)
		existing := st.names[r.Name]
		if err == nil && (r.Name == "" || len(r.Name) > messaging.MaxChannelNameBytes || !utf8.ValidString(r.Name) || opts.Urgency > messaging.Normal) {
			err = messaging.ErrInvalidArgument
		}
		if err == nil && existing != nil && existing.Closing != "" {
			err = messaging.ErrQueueClosing
		}
		if err == nil && existing != nil && !compatible(existing, opts) {
			err = messaging.ErrConflict
		}
		if err == nil && existing == nil && len(st.channels) >= s.cfg.Messaging.Limits.MaxChannels {
			err = messaging.ErrFull
		}
		candidate := existing
		if err == nil && candidate == nil {
			urgency, echo := opts.Urgency, s.cfg.Messaging.DefaultChannelEcho
			if urgency == messaging.Unspecified {
				urgency = s.cfg.Messaging.DefaultChannelUrgency
			}
			if opts.Echo != nil {
				echo = *opts.Echo
			}
			allocation := s.change()
			ids, allocationErr := allocation.reserveIDs(1)
			if allocationErr == nil {
				allocationErr = s.persist(allocation.commands)
			}
			if allocationErr != nil {
				st.mu.Unlock()
				return s.unavailable(allocationErr)
			}
			candidate = &channelState{ID: messaging.QueueID(wordid.Prefix("channel", ids[0])), Name: strings.Clone(r.Name), Owner: []byte(a.ID), OwnerInbox: a.Inbox, Urgency: urgency, Echo: echo, Members: make(map[messaging.QueueID]bool)}
		}
		var createOp, subscribeOp messaging.OperationContext
		if err == nil {
			createOp = s.channelContext(ctx, a, messaging.CreateOperation, candidate)
			subscribeOp = s.channelContext(ctx, a, messaging.SubscribeOperation, candidate)
		}
		st.mu.Unlock()
		if err == nil && existing == nil {
			err = s.authorize(createOp)
		}
		if err == nil {
			err = s.authorize(subscribeOp)
		}
		st.mu.Lock()
		client, res = s.auth(ctx, r)
		if client == nil {
			st.mu.Unlock()
			return res
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if a != nil && st.agents[a.ID] != a {
			err = messaging.ErrUnregistered
		}
		if err == nil && st.names[r.Name] != existing {
			st.mu.Unlock()
			continue
		}
		if err == nil && candidate.Closing != "" {
			err = messaging.ErrQueueClosing
		}
		if err == nil && existing == nil && len(st.channels) >= s.cfg.Messaging.Limits.MaxChannels {
			err = messaging.ErrFull
		}
		m := s.change()
		result := wire.Response{}
		if err == nil {
			var next *channelState
			if existing == nil {
				next = candidate
				m.channels[next.ID] = next
				m.events = append(m.events, messaging.Event{Kind: messaging.QueueCreated, Operation: messaging.SubscribeOperation, AgentID: a.ID, Queue: next.ID})
			} else {
				next = m.channel(existing)
			}
			if !next.Members[a.Inbox] {
				next.Members[a.Inbox] = true
				m.events = append(m.events, messaging.Event{Kind: messaging.Subscribed, Operation: messaging.SubscribeOperation, AgentID: a.ID, Queue: next.ID, Count: 1})
			}
			result.Queue = next.ID
		}
		return s.completeChannel(ctx, client, r, hash, result, m, err)
	}
}
func (s *Server) queues(ctx context.Context, client *clientState, r wire.Request, hash string) wire.Response {
	st := s.store
	st.mu.Lock()
	client, res := s.auth(ctx, r)
	if client == nil {
		st.mu.Unlock()
		return res
	}
	var a *agentState
	var err error
	if r.Kind == "queues" {
		a, err = s.boundAgent(client, r)
	}
	ops := make([]messaging.OperationContext, 0, len(st.channels))
	if err == nil {
		for _, c := range st.channels {
			ops = append(ops, s.channelContext(ctx, a, messaging.QueuesOperation, c))
		}
	}
	st.mu.Unlock()
	result := wire.Response{}
	if err == nil {
		for _, op := range ops {
			info := *op.Channel
			if a != nil {
				e := s.authorize(op)
				if errors.Is(e, messaging.ErrDenied) {
					continue
				}
				if e != nil {
					err = e
					break
				}
			}
			result.Queues = append(result.Queues, wire.QueueInfo{ID: info.ID, Name: info.Name, OwnerID: []byte(info.OwnerID), Urgency: info.Urgency, Echo: info.Echo, Subscribers: info.Subscribers, Closing: info.Closing})
		}
	}
	slices.SortFunc(result.Queues, func(a, b wire.QueueInfo) int { return strings.Compare(a.Name, b.Name) })
	st.mu.Lock()
	client, res = s.auth(ctx, r)
	if client == nil {
		st.mu.Unlock()
		return res
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if a != nil && st.agents[a.ID] != a {
		err = messaging.ErrUnregistered
	}
	return s.completeChannel(ctx, client, r, hash, result, s.change(), err)
}
func (s *Server) beginRemoval(ctx context.Context, client *clientState, r wire.Request, hash string) wire.Response {
	st := s.store
	st.mu.Lock()
	client, res := s.auth(ctx, r)
	if client == nil {
		st.mu.Unlock()
		return res
	}
	var a *agentState
	var err error
	if r.Kind != "begin_host_delete" {
		a, err = s.boundAgent(client, r)
	}
	c := st.channels[r.Queue]
	if err == nil && c == nil {
		err = messaging.ErrUnknownQueue
		if st.inboxes[r.Queue] != nil {
			err = messaging.ErrDenied
		}
	}
	if err == nil && c.Closing != "" {
		err = messaging.ErrQueueClosing
	}
	if err == nil && (r.Token == "" || len(r.Token) > 128) {
		err = messaging.ErrInvalidArgument
	}
	if err == nil && st.pending[r.Token] != nil {
		err = messaging.ErrConflict
	}
	var op messaging.OperationContext
	if err == nil {
		op = s.channelContext(ctx, a, channelOperationName(r.Kind), c)
	}
	st.mu.Unlock()
	if err == nil && a != nil {
		err = s.authorize(op)
	}
	st.mu.Lock()
	client, res = s.auth(ctx, r)
	if client == nil {
		st.mu.Unlock()
		return res
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if a != nil && st.agents[a.ID] != a {
		err = messaging.ErrUnregistered
	}
	if c != nil && st.channels[c.ID] != c {
		err = messaging.ErrUnknownQueue
	}
	if err == nil && c.Closing != "" {
		err = messaging.ErrQueueClosing
	}
	m := s.change()
	result := wire.Response{}
	if err == nil {
		blocked := false
		if r.Kind == "begin_unsubscribe" {
			blocked = c.Members[a.Inbox] && reserves(a, c.ID)
		} else {
			for inbox := range c.Members {
				if member := st.inboxes[inbox]; member != nil && reserves(member, c.ID) {
					blocked = true
					break
				}
			}
		}
		if blocked && len(st.pending) >= s.cfg.MaxPendingChannelOperations {
			err = messaging.ErrFull
		} else {
			pending := &pendingState{Token: r.Token, Client: client.ID, Kind: r.Kind, Queue: c.ID}
			if a != nil {
				pending.AgentID = []byte(a.ID)
				pending.Inbox = a.Inbox
			}
			if r.Delete != nil {
				pending.Discard = r.Delete.Discard
			}
			if r.Kind != "begin_unsubscribe" {
				next := m.channel(c)
				next.Closing = r.Token
				m.events = append(m.events, messaging.Event{Kind: messaging.QueueClosing, Operation: messaging.DeleteQueueOperation, AgentID: string(r.AgentID), Queue: c.ID})
				for _, other := range st.pending {
					if other.Queue == c.ID && other.Kind == "begin_unsubscribe" {
						m.intent(other).Fenced = true
						m.lifecycle[other.Client] = true
					}
				}
				m.wakeMembers(c)
			}
			if blocked {
				m.pending[pending.Token] = pending
				result.Pending = true
			} else {
				result, err = s.finishRemoval(ctx, m, pending)
			}
		}
	}
	return s.completeChannel(ctx, client, r, hash, result, m, err)
}
func (s *Server) finishRemovalRequest(ctx context.Context, client *clientState, r wire.Request, hash string) wire.Response {
	st := s.store
	st.mu.Lock()
	client, res := s.auth(ctx, r)
	if client == nil {
		st.mu.Unlock()
		return res
	}
	m := s.change()
	result := wire.Response{}
	p := st.pending[r.Token]
	var err error
	if p != nil {
		if p.Client != client.ID || string(p.AgentID) != string(r.AgentID) || p.Inbox != r.Inbox || p.Queue != r.Queue {
			err = messaging.ErrDenied
		} else if r.Kind == "cancel_channel" {
			m.reopen(p)
			m.pending[p.Token] = nil
			m.wakeChannel(p.Queue)
		} else {
			result, err = s.finishRemoval(ctx, m, p)
		}
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return s.completeChannel(ctx, client, r, hash, result, m, err)
}
func (s *Server) finishRemoval(ctx context.Context, m *mutation, p *pendingState) (wire.Response, error) {
	st := s.store
	result := wire.Response{}
	terminal := func(err error) (wire.Response, error) {
		m.reopen(p)
		m.pending[p.Token] = nil
		m.events = append(m.events, messaging.Event{Kind: messaging.Rejected, Operation: channelOperationName(p.Kind), AgentID: string(p.AgentID), Queue: p.Queue, Err: err})
		return wire.Failure(err), nil
	}
	if p.Failure.Code != "" {
		return terminal(p.Failure.Error())
	}
	if p.Fenced {
		return terminal(messaging.ErrQueueClosing)
	}
	var a *agentState
	if p.Inbox != "" {
		a = st.inboxes[p.Inbox]
		if a == nil || a.Client != p.Client || a.ID != string(p.AgentID) {
			return terminal(messaging.ErrUnregistered)
		}
	}
	c := st.channels[p.Queue]
	if staged, ok := m.channels[p.Queue]; ok {
		c = staged
	}
	if c == nil {
		return terminal(messaging.ErrUnknownQueue)
	}
	if p.Kind == "begin_unsubscribe" {
		if c.Closing != "" {
			return terminal(messaging.ErrQueueClosing)
		}
		if !c.Members[a.Inbox] {
			m.pending[p.Token] = nil
			return result, nil
		}
		if reserves(a, c.ID) {
			result.Pending = true
			return result, nil
		}
		count, bytes, err := m.dropChannel(ctx, c, a)
		if err != nil {
			return result, err
		}
		delete(m.channel(c).Members, a.Inbox)
		m.pending[p.Token] = nil
		m.events = append(m.events, messaging.Event{Kind: messaging.Unsubscribed, Operation: messaging.UnsubscribeOperation, AgentID: a.ID, Queue: c.ID, Count: count, Bytes: bytes})
		m.messages[a.Inbox] = true
		return result, nil
	}
	if c.Closing != p.Token {
		return terminal(messaging.ErrQueueClosing)
	}
	for inbox := range c.Members {
		if member := st.inboxes[inbox]; member != nil && reserves(member, c.ID) {
			result.Pending = true
			return result, nil
		}
	}
	if !p.Discard {
		for inbox := range c.Members {
			member := st.inboxes[inbox]
			if member == nil {
				continue
			}
			refs, err := st.allRefs(ctx, member)
			if err != nil {
				return result, err
			}
			for _, ref := range refs {
				if ref.Queue == c.ID {
					return terminal(messaging.ErrNotEmpty)
				}
			}
		}
	}
	count, bytes, err := m.dropChannel(ctx, c, nil)
	if err != nil {
		return result, err
	}
	m.wakeMembers(c)
	m.channels[c.ID] = nil
	m.pending[p.Token] = nil
	m.wakeChannel(c.ID)
	m.events = append(m.events, messaging.Event{Kind: messaging.QueueDeleted, Operation: messaging.DeleteQueueOperation, AgentID: string(p.AgentID), Queue: c.ID, Count: count, Bytes: bytes})
	return result, nil
}
