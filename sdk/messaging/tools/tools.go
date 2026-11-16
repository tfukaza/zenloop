// Package tools provides explicitly selected, identity-bound messaging tools.
// Broker binding alone exposes none of these tools. All tools execute in the
// foreground and operate as their invoking agent, never as broker administrators.
// Inspired by Kaleado's https://github.com/Kaleado/nqueue and
// https://github.com/Kaleado/nchat; independently implemented in Go.
package tools

import (
	"encoding/json"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/tool"
)

const (
	PublishName        = "publish"
	PublishDescription = "Publish to an inbox or channel. Success confirms admission, not recipient processing. Sender identity is your own agent."
)

// zenloop:input-schema schemas/publish.input.json
// zenloop:output-schema schemas/publish.output.json
type Publish struct{ agent *sdk.Session }

func (t Publish) Run(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	var args struct {
		Queue   messaging.QueueID `json:"queue"`
		Body    string            `json:"body"`
		Urgency string            `json:"urgency"`
	}
	if err := tool.DecodeArguments(raw, &args); err != nil {
		return nil, err
	}
	urgency, err := parseUrgency(args.Urgency)
	if err != nil {
		return nil, err
	}
	receipt, err := t.agent.Publish(ctx, args.Queue, messaging.Outgoing{Body: args.Body, Urgency: urgency})
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		MessageID  messaging.MessageID `json:"message_id"`
		Queue      messaging.QueueID   `json:"queue"`
		Recipients int                 `json:"recipients"`
	}{receipt.MessageID, receipt.Queue, receipt.Recipients})
}

const (
	SubscribeName        = "subscribe"
	SubscribeDescription = "Join a named channel, creating it if missing. The first subscriber owns it; incompatible explicit options are rejected."
)

// zenloop:input-schema schemas/subscribe.input.json
// zenloop:output-schema schemas/subscribe.output.json
type Subscribe struct{ agent *sdk.Session }

func (t Subscribe) Run(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	var args struct {
		Name    string `json:"name"`
		Urgency string `json:"urgency"`
		Echo    *bool  `json:"echo"`
	}
	if err := tool.DecodeArguments(raw, &args); err != nil {
		return nil, err
	}
	urgency, err := parseUrgency(args.Urgency)
	if err != nil {
		return nil, err
	}
	queue, err := t.agent.Subscribe(ctx, args.Name, messaging.ChannelOptions{Urgency: urgency, Echo: args.Echo})
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Queue messaging.QueueID `json:"queue"`
	}{queue})
}

const (
	UnsubscribeName        = "unsubscribe"
	UnsubscribeDescription = "Leave a channel and discard your unread copies of its messages. Other subscribers are unaffected."
)

// zenloop:input-schema schemas/unsubscribe.input.json
// zenloop:output-schema schemas/unsubscribe.output.json
type Unsubscribe struct{ agent *sdk.Session }

func (t Unsubscribe) Run(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	var args struct {
		Queue messaging.QueueID `json:"queue"`
	}
	if err := tool.DecodeArguments(raw, &args); err != nil {
		return nil, err
	}
	if err := t.agent.Unsubscribe(ctx, args.Queue); err != nil {
		return nil, err
	}
	return json.RawMessage(`{"ok":true}`), nil
}

const (
	ListQueuesName        = "list_queues"
	ListQueuesDescription = "List named channels visible to you, including channels currently closing."
)

// zenloop:input-schema schemas/list_queues.input.json
// zenloop:output-schema schemas/list_queues.output.json
type ListQueues struct{ agent *sdk.Session }

func (t ListQueues) Run(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	if err := tool.DecodeArguments(raw, &struct{}{}); err != nil {
		return nil, err
	}
	queues, err := t.agent.Queues(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]queueOutput, len(queues))
	for i, q := range queues {
		items[i] = queueOutput{q.ID, q.Name, q.OwnerID, urgencyName(q.Urgency), q.Echo, q.Subscribers, q.Closing}
	}
	return json.Marshal(struct {
		Queues []queueOutput `json:"queues"`
	}{items})
}

const (
	PeekMessagesName        = "peek_messages"
	PeekMessagesDescription = "Inspect your pending inbox without draining it. Supply positive message and body-byte budgets within the host's delivery limits. urgent_only excludes normal messages."
)

// zenloop:input-schema schemas/peek_messages.input.json
// zenloop:output-schema schemas/peek_messages.output.json
type PeekMessages struct{ agent *sdk.Session }

func (t PeekMessages) Run(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	var args struct {
		MaxMessages int  `json:"max_messages"`
		MaxBytes    int  `json:"max_bytes"`
		UrgentOnly  bool `json:"urgent_only"`
	}
	if err := tool.DecodeArguments(raw, &args); err != nil {
		return nil, err
	}
	messages, err := t.agent.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: args.MaxMessages, MaxBytes: args.MaxBytes, UrgentOnly: args.UrgentOnly})
	if err != nil {
		return nil, err
	}
	items := make([]messageOutput, len(messages))
	for i, m := range messages {
		items[i] = messageOutput{m.ID, m.From, m.Queue, m.Body, urgencyName(m.Urgency)}
	}
	return json.Marshal(struct {
		Messages []messageOutput `json:"messages"`
	}{items})
}

const (
	DeleteQueueName        = "delete_queue"
	DeleteQueueDescription = "Delete a channel under agent authorization, normally owner-only. Unread messages prevent deletion unless discard is explicitly true. Private inboxes cannot be deleted."
)

// zenloop:input-schema schemas/delete_queue.input.json
// zenloop:output-schema schemas/delete_queue.output.json
type DeleteQueue struct{ agent *sdk.Session }

func (t DeleteQueue) Run(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	var args struct {
		Queue   messaging.QueueID `json:"queue"`
		Discard bool              `json:"discard"`
	}
	if err := tool.DecodeArguments(raw, &args); err != nil {
		return nil, err
	}
	if err := t.agent.DeleteQueue(ctx, args.Queue, messaging.DeleteOptions{Discard: args.Discard}); err != nil {
		return nil, err
	}
	return json.RawMessage(`{"ok":true}`), nil
}

// BindAgent returns an independent binding to the invoking runtime agent.
func (Publish) BindAgent(a *sdk.Session) tool.Tool      { return Publish{agent: a} }
func (Subscribe) BindAgent(a *sdk.Session) tool.Tool    { return Subscribe{agent: a} }
func (Unsubscribe) BindAgent(a *sdk.Session) tool.Tool  { return Unsubscribe{agent: a} }
func (ListQueues) BindAgent(a *sdk.Session) tool.Tool   { return ListQueues{agent: a} }
func (PeekMessages) BindAgent(a *sdk.Session) tool.Tool { return PeekMessages{agent: a} }
func (DeleteQueue) BindAgent(a *sdk.Session) tool.Tool  { return DeleteQueue{agent: a} }

func (Publish) RequiresForeground() bool      { return true }
func (Subscribe) RequiresForeground() bool    { return true }
func (Unsubscribe) RequiresForeground() bool  { return true }
func (ListQueues) RequiresForeground() bool   { return true }
func (PeekMessages) RequiresForeground() bool { return true }
func (DeleteQueue) RequiresForeground() bool  { return true }

type queueOutput struct {
	ID          messaging.QueueID `json:"id"`
	Name        string            `json:"name"`
	OwnerID     string            `json:"owner_id"`
	Urgency     string            `json:"urgency"`
	Echo        bool              `json:"echo"`
	Subscribers int               `json:"subscribers"`
	Closing     bool              `json:"closing"`
}
type messageOutput struct {
	ID      messaging.MessageID `json:"id"`
	From    string              `json:"from"`
	Queue   messaging.QueueID   `json:"queue"`
	Body    string              `json:"body"`
	Urgency string              `json:"urgency"`
}

func parseUrgency(value string) (messaging.Urgency, error) {
	switch value {
	case "":
		return messaging.Unspecified, nil
	case "urgent":
		return messaging.Urgent, nil
	case "normal":
		return messaging.Normal, nil
	default:
		return messaging.Unspecified, messaging.ErrInvalidArgument
	}
}
func urgencyName(value messaging.Urgency) string {
	if value == messaging.Urgent {
		return "urgent"
	}
	return "normal"
}
