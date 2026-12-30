// Package tools provides explicitly selected, identity-bound messaging tools.
// Broker binding alone exposes none of these tools. All tools execute in the
// foreground and operate as their invoking agent, never as broker administrators.
// Inspired by Kaleado's https://github.com/Kaleado/nqueue and
// https://github.com/Kaleado/nchat; independently implemented in Go.
package tools

import (
	"context"
	"fmt"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/tool"
)

const (
	SendDMName        = "send_dm"
	SendDMDescription = "Send a direct message to an agent ID. Success confirms admission, not recipient processing."
)

// SendDM sends a direct message as the invoking agent.
type SendDM struct{ agent *sdk.Session }

// SendDMInput addresses a direct message. An empty Urgency selects the broker default.
type SendDMInput struct {
	AgentID string `json:"agent_id" description:"Recipient agent ID for a direct message." schema:"minLength=1"`
	Body    string `json:"body"`
	Urgency string `json:"urgency,omitempty" schema:"enum=urgent|normal"`
}

func (t SendDM) Run(ctx tool.Context, input SendDMInput) (*ReceiptOutput, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	out, err := outgoing(input.Body, input.Urgency)
	if err != nil {
		return nil, err
	}
	return receiptOutput(t.agent.Send(ctx, input.AgentID, out))
}

const (
	PublishName        = "publish"
	PublishDescription = "Broadcast a message to a channel ID. Success confirms admission, not recipient processing."
)

// Publish broadcasts a message as the invoking agent.
type Publish struct{ agent *sdk.Session }

// PublishInput addresses a channel broadcast. An empty Urgency selects the broker default.
type PublishInput struct {
	ChannelID messaging.QueueID `json:"channel_id" description:"Channel ID for a broadcast." schema:"minLength=1"`
	Body      string            `json:"body"`
	Urgency   string            `json:"urgency,omitempty" schema:"enum=urgent|normal"`
}

func (t Publish) Run(ctx tool.Context, input PublishInput) (*ReceiptOutput, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	if input.ChannelID == "" {
		return nil, fmt.Errorf("%w: channel_id must be a nonempty string", messaging.ErrInvalidArgument)
	}
	out, err := outgoing(input.Body, input.Urgency)
	if err != nil {
		return nil, err
	}
	return receiptOutput(t.agent.Publish(ctx, input.ChannelID, out))
}

// ReceiptOutput confirms that a message was admitted for its recipients.
type ReceiptOutput struct {
	MessageID  messaging.MessageID `json:"message_id"`
	Recipients int                 `json:"recipients" schema:"minimum=0,maximum=none"`
}

func outgoing(body, urgency string) (messaging.Outgoing, error) {
	parsed, err := parseUrgency(urgency)
	return messaging.Outgoing{Body: body, Urgency: parsed}, err
}

func receiptOutput(receipt messaging.Receipt, err error) (*ReceiptOutput, error) {
	if err != nil {
		return nil, err
	}
	return &ReceiptOutput{MessageID: receipt.MessageID, Recipients: receipt.Recipients}, nil
}

const (
	SubscribeName        = "subscribe"
	SubscribeDescription = "Join an existing named channel. Use list_channels to discover channel names."
)

type Subscribe struct{ agent *sdk.Session }

func (t Subscribe) Run(ctx tool.Context, input JoinChannelInput) (*JoinChannelOutput, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	return joinChannel(ctx, input, t.agent.Subscribe)
}

const (
	CreateChannelName        = "create_channel"
	CreateChannelDescription = "Create a new named channel and join it as its owner. The name must be unused."
)

// CreateChannel creates and joins a named channel as the invoking agent.
type CreateChannel struct{ agent *sdk.Session }

func (t CreateChannel) Run(ctx tool.Context, input JoinChannelInput) (*JoinChannelOutput, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	return joinChannel(ctx, input, t.agent.CreateChannel)
}

// JoinChannelInput names a channel and the caller's delivery options for it.
type JoinChannelInput struct {
	Name    string `json:"name"`
	Urgency string `json:"urgency,omitempty" schema:"enum=urgent|normal"`
	Echo    *bool  `json:"echo,omitempty" schema:"nullable=false"`
}

// JoinChannelOutput identifies the channel the caller now subscribes to.
type JoinChannelOutput struct {
	ChannelID messaging.QueueID `json:"channel_id"`
}

func joinChannel(ctx tool.Context, input JoinChannelInput, operation func(context.Context, string, messaging.ChannelOptions) (messaging.QueueID, error)) (*JoinChannelOutput, error) {
	urgency, err := parseUrgency(input.Urgency)
	if err != nil {
		return nil, err
	}
	channelID, err := operation(ctx, input.Name, messaging.ChannelOptions{Urgency: urgency, Echo: input.Echo})
	if err != nil {
		return nil, err
	}
	return &JoinChannelOutput{ChannelID: channelID}, nil
}

const (
	UnsubscribeName        = "unsubscribe"
	UnsubscribeDescription = "Leave a channel and discard your unread copies of its messages. Other subscribers are unaffected."
)

type Unsubscribe struct{ agent *sdk.Session }

// UnsubscribeInput identifies the channel to leave.
type UnsubscribeInput struct {
	ChannelID messaging.QueueID `json:"channel_id"`
}

func (t Unsubscribe) Run(ctx tool.Context, input UnsubscribeInput) (*OKOutput, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	if err := t.agent.Unsubscribe(ctx, input.ChannelID); err != nil {
		return nil, err
	}
	return &OKOutput{OK: true}, nil
}

// OKOutput acknowledges an operation that returns no other data.
type OKOutput struct {
	OK bool `json:"ok"`
}

const (
	ListChannelsName        = "list_channels"
	ListChannelsDescription = "List named channels visible to you, including channels currently closing."
)

// ListChannels lists named channels visible to the invoking agent.
type ListChannels struct{ agent *sdk.Session }

// ListChannelsInput takes no arguments.
type ListChannelsInput struct{}

// ListChannelsOutput lists the named channels visible to the caller.
type ListChannelsOutput struct {
	Channels []ChannelEntry `json:"channels" schema:"nullable=false"`
}

// ChannelEntry describes one named channel visible to the caller.
type ChannelEntry struct {
	ID          messaging.QueueID `json:"id"`
	Name        string            `json:"name"`
	OwnerID     string            `json:"owner_id"`
	Urgency     string            `json:"urgency" schema:"enum=urgent|normal"`
	Echo        bool              `json:"echo"`
	Subscribers int               `json:"subscribers" schema:"minimum=0,maximum=none"`
	Closing     bool              `json:"closing"`
}

func (t ListChannels) Run(ctx tool.Context, _ ListChannelsInput) (*ListChannelsOutput, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	channels, err := t.agent.Channels(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]ChannelEntry, len(channels))
	for i, c := range channels {
		items[i] = ChannelEntry{c.ID, c.Name, c.OwnerID, urgencyName(c.Urgency), c.Echo, c.Subscribers, c.Closing}
	}
	return &ListChannelsOutput{Channels: items}, nil
}

// ConfigureDefinition removes the empty required list that the generator emits
// for an input without required fields; the published parameters omit it.
func (ListChannels) ConfigureDefinition(d *tool.Definition) { delete(d.Parameters, "required") }

const (
	PeekMessagesName        = "peek_messages"
	PeekMessagesDescription = "Inspect your pending inbox without draining it. Supply positive message and body-byte budgets within the host's delivery limits. urgent_only excludes normal messages."
)

type PeekMessages struct{ agent *sdk.Session }

// PeekMessagesInput bounds one inbox inspection by message count and body bytes.
type PeekMessagesInput struct {
	MaxMessages int  `json:"max_messages" schema:"minimum=1,maximum=none"`
	MaxBytes    int  `json:"max_bytes" schema:"minimum=1,maximum=none"`
	UrgentOnly  bool `json:"urgent_only,omitempty"`
}

// PeekMessagesOutput lists the inspected messages, which remain pending.
type PeekMessagesOutput struct {
	Messages []MessageEntry `json:"messages" schema:"nullable=false"`
}

// MessageEntry describes one pending message without removing it from the inbox.
type MessageEntry struct {
	ID      messaging.MessageID `json:"id"`
	From    string              `json:"from"`
	Queue   messaging.QueueID   `json:"queue"`
	Body    string              `json:"body"`
	Urgency string              `json:"urgency" schema:"enum=urgent|normal"`
}

func (t PeekMessages) Run(ctx tool.Context, input PeekMessagesInput) (*PeekMessagesOutput, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	messages, err := t.agent.PeekMessages(ctx, messaging.ReadOptions{MaxMessages: input.MaxMessages, MaxBytes: input.MaxBytes, UrgentOnly: input.UrgentOnly})
	if err != nil {
		return nil, err
	}
	items := make([]MessageEntry, len(messages))
	for i, m := range messages {
		items[i] = MessageEntry{m.ID, m.From, m.Queue, m.Body, urgencyName(m.Urgency)}
	}
	return &PeekMessagesOutput{Messages: items}, nil
}

const (
	DeleteChannelName        = "delete_channel"
	DeleteChannelDescription = "Delete a channel under agent authorization, normally owner-only. Unread messages prevent deletion unless discard is explicitly true. Private inboxes cannot be deleted."
)

// DeleteChannel removes a named channel under the invoking agent's authorization.
type DeleteChannel struct{ agent *sdk.Session }

// DeleteChannelInput identifies the channel to delete. Discard permits deletion
// while unread messages remain.
type DeleteChannelInput struct {
	ChannelID messaging.QueueID `json:"channel_id"`
	Discard   bool              `json:"discard,omitempty"`
}

func (t DeleteChannel) Run(ctx tool.Context, input DeleteChannelInput) (*OKOutput, error) {
	if t.agent == nil {
		return nil, messaging.ErrUnsupported
	}
	if err := t.agent.DeleteChannel(ctx, input.ChannelID, messaging.DeleteChannelOptions{Discard: input.Discard}); err != nil {
		return nil, err
	}
	return &OKOutput{OK: true}, nil
}

// BindAgent returns an independent binding to the invoking runtime agent.
func (SendDM) BindAgent(a *sdk.Session) tool.Tool        { return SendDM{agent: a} }
func (Publish) BindAgent(a *sdk.Session) tool.Tool       { return Publish{agent: a} }
func (Subscribe) BindAgent(a *sdk.Session) tool.Tool     { return Subscribe{agent: a} }
func (CreateChannel) BindAgent(a *sdk.Session) tool.Tool { return CreateChannel{agent: a} }
func (Unsubscribe) BindAgent(a *sdk.Session) tool.Tool   { return Unsubscribe{agent: a} }
func (ListChannels) BindAgent(a *sdk.Session) tool.Tool  { return ListChannels{agent: a} }
func (PeekMessages) BindAgent(a *sdk.Session) tool.Tool  { return PeekMessages{agent: a} }
func (DeleteChannel) BindAgent(a *sdk.Session) tool.Tool { return DeleteChannel{agent: a} }

func (SendDM) RequiresForeground() bool        { return true }
func (CreateChannel) RequiresForeground() bool { return true }
func (Publish) RequiresForeground() bool       { return true }
func (Subscribe) RequiresForeground() bool     { return true }
func (Unsubscribe) RequiresForeground() bool   { return true }
func (ListChannels) RequiresForeground() bool  { return true }
func (PeekMessages) RequiresForeground() bool  { return true }
func (DeleteChannel) RequiresForeground() bool { return true }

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

//go:generate go run github.com/tfukaza/zenloop/sdk/cmd/zenloop-toolgen .
