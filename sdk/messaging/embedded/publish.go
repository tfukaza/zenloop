package embedded

import (
	"context"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/wordid"
)

func (a *agent) Send(ctx context.Context, agentID string, out messaging.Outgoing) (messaging.Receipt, error) {
	if agentID == "" || len(agentID) > messaging.MaxAgentIDBytes {
		return messaging.Receipt{}, messaging.ErrInvalidArgument
	}
	return a.publish(ctx, agentID, "", out)
}

func (a *agent) Publish(ctx context.Context, channelID messaging.QueueID, out messaging.Outgoing) (messaging.Receipt, error) {
	return a.publish(ctx, "", channelID, out)
}

func (a *agent) publish(ctx context.Context, recipientID string, channelID messaging.QueueID, out messaging.Outgoing) (receipt messaging.Receipt, err error) {
	b := a.broker
	ctx, finish, err := b.begin(ctx)
	if err != nil {
		return messaging.Receipt{}, err
	}
	defer finish()
	op := messaging.OperationContext{Context: ctx, Operation: messaging.PublishOperation, AgentID: a.id, RecipientID: recipientID, Queue: channelID}
	b.mu.Lock()
	err = a.valid(ctx)
	var recipient *agent
	var c *channel
	if err == nil {
		if recipientID != "" {
			recipient = b.agents[recipientID]
			if recipient == nil {
				err = messaging.ErrUnregistered
			} else {
				op.Queue = recipient.queue
			}
		} else {
			c = b.channels[channelID]
			if c == nil {
				err = messaging.ErrUnknownChannel
			} else {
				op = a.channelOperation(ctx, messaging.PublishOperation, c)
				if c.closing {
					err = messaging.ErrChannelClosing
				}
			}
		}
	}
	b.mu.Unlock()
	if err == nil {
		err = a.validateOutgoing(out)
	}
	if err == nil {
		err = a.authorize(op)
	}
	if err == nil {
		callbacks := b.cfg.Callbacks
		if c != nil {
			b.mu.Lock()
			op = a.channelOperation(ctx, messaging.PublishOperation, c)
			b.mu.Unlock()
		}
		defer func() {
			if callbacks.AfterPublish != nil {
				callbacks.AfterPublish(messaging.PublishResultContext{PublishContext: publishContext(op, out), Receipt: receipt, Err: err})
			}
		}()
		if callbacks.PreparePublish != nil {
			out, err = callbacks.PreparePublish(publishContext(op, out))
			if err != nil {
				err = fmt.Errorf("prepare publish callback: %w", err)
			}
		}
		if err == nil {
			if out.Urgency == messaging.Unspecified {
				out.Urgency = b.cfg.DefaultUrgency
				if op.Channel != nil {
					out.Urgency = op.Channel.Urgency
				}
			}
			err = a.validateOutgoing(out)
		}
		if err == nil {
			err = b.check(ctx)
		}
		if err == nil && callbacks.BeforePublish != nil {
			err = callbacks.BeforePublish(publishContext(op, out))
			if err != nil {
				err = fmt.Errorf("before publish callback: %w", err)
			}
		}
	}

	if err != nil {
		return messaging.Receipt{}, b.reject(op, err)
	}
	b.mu.Lock()
	err = a.valid(ctx)
	if err == nil && recipient != nil && b.agents[recipientID] != recipient {
		err = messaging.ErrUnregistered
	}
	if err == nil && c != nil && b.channels[channelID] != c {
		err = messaging.ErrUnknownChannel
	}
	if err == nil && c != nil && c.closing {
		err = messaging.ErrChannelClosing
	}
	if err == nil {
		receipt, err = a.commitPublish(ctx, op.Queue, out, recipient, c)
	}
	b.mu.Unlock()
	if err != nil {
		return messaging.Receipt{}, b.reject(op, err)
	}
	e := event(op, messaging.Published)
	e.MessageID = receipt.MessageID
	e.Count = receipt.Recipients
	e.Bytes = len(out.Body) * receipt.Recipients
	b.emit(ctx, e)
	return receipt, nil
}

func (a *agent) validateOutgoing(out messaging.Outgoing) error {
	if out.Urgency > messaging.Normal {
		return fmt.Errorf("%w: urgency", messaging.ErrInvalidArgument)
	}
	if len(out.Body) > a.broker.cfg.Limits.MaxMessageBytes {
		return messaging.ErrTooLarge
	}
	return nil
}

// commitPublish holds the broker lock through quota validation and fanout. Bodies
// are copied once; logical quotas still charge every independent pending delivery.
func (a *agent) commitPublish(ctx context.Context, to messaging.QueueID, out messaging.Outgoing, direct *agent, c *channel) (messaging.Receipt, error) {
	b := a.broker
	l, n := b.cfg.Limits, len(out.Body)
	recipients := 1
	if c != nil {
		recipients = 0
		for member := range c.members {
			if member == a && !c.echo {
				continue
			}
			if member.count >= l.MaxInboxMessages || n > l.MaxInboxBytes-member.bytes {
				return messaging.Receipt{}, messaging.ErrFull
			}
			recipients++
		}
	} else if direct.count >= l.MaxInboxMessages || n > l.MaxInboxBytes-direct.bytes {
		return messaging.Receipt{}, messaging.ErrFull
	}
	if recipients == 0 {
		return messaging.Receipt{}, messaging.ErrNoRecipients
	}
	if recipients > l.MaxPendingMessages-b.count || (n > 0 && recipients > (l.MaxPendingBytes-b.bytes)/n) {
		return messaging.Receipt{}, messaging.ErrFull
	}
	id, err := wordid.Local().Next(ctx, "message")
	if err != nil {
		return messaging.Receipt{}, err
	}
	m := messaging.Message{ID: messaging.MessageID(id), From: a.id, Queue: to, Body: strings.Clone(out.Body), Urgency: out.Urgency}
	if c == nil {
		direct.enqueue(m)
	} else {
		for member := range c.members {
			if member != a || c.echo {
				member.enqueue(m)
			}
		}
	}
	b.count += recipients
	b.bytes += n * recipients
	return messaging.Receipt{MessageID: m.ID, Queue: to, Recipients: recipients}, nil
}

// publishContext isolates each callback's mutable channel metadata.
func publishContext(op messaging.OperationContext, out messaging.Outgoing) messaging.PublishContext {
	if op.Channel != nil {
		channel := *op.Channel
		op.Channel = &channel
	}
	return messaging.PublishContext{OperationContext: op, Outgoing: out}
}
