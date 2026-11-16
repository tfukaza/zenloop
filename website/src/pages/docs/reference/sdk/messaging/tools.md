---
layout: ../../../../../layouts/Docs.astro
title: "sdk/messaging/tools API"
---

# sdk/messaging/tools API


Import `github.com/tfukaza/zenloop/sdk/messaging/tools`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/messaging/tools)

```go
package tools // import "github.com/tfukaza/zenloop/sdk/messaging/tools"

Package tools provides explicitly selected, identity-bound messaging tools.
Broker binding alone exposes none of these tools. All tools execute
in the foreground and operate as their invoking agent, never as broker
administrators. Inspired by Kaleado's https://github.com/Kaleado/nqueue and
https://github.com/Kaleado/nchat; independently implemented in Go.

CONSTANTS

const (
	PublishName        = "publish"
	PublishDescription = "Publish to an inbox or channel. Success confirms admission, not recipient processing. Sender identity is your own agent."
)
const (
	SubscribeName        = "subscribe"
	SubscribeDescription = "Join a named channel, creating it if missing. The first subscriber owns it; incompatible explicit options are rejected."
)
const (
	UnsubscribeName        = "unsubscribe"
	UnsubscribeDescription = "Leave a channel and discard your unread copies of its messages. Other subscribers are unaffected."
)
const (
	ListQueuesName        = "list_queues"
	ListQueuesDescription = "List named channels visible to you, including channels currently closing."
)
const (
	PeekMessagesName        = "peek_messages"
	PeekMessagesDescription = "Inspect your pending inbox without draining it. Supply positive message and body-byte budgets within the host's delivery limits. urgent_only excludes normal messages."
)
const (
	DeleteQueueName        = "delete_queue"
	DeleteQueueDescription = "Delete a channel under agent authorization, normally owner-only. Unread messages prevent deletion unless discard is explicitly true. Private inboxes cannot be deleted."
)

TYPES

type DeleteQueue struct {
	// Has unexported fields.
}
    zenloop:input-schema schemas/delete_queue.input.json zenloop:output-schema
    schemas/delete_queue.output.json

func (DeleteQueue) BindAgent(a *sdk.Session) tool.Tool

func (t DeleteQueue) Definition() tool.Definition

func (t DeleteQueue) Execute(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error)

func (DeleteQueue) RequiresForeground() bool

func (t DeleteQueue) Run(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error)

type ListQueues struct {
	// Has unexported fields.
}
    zenloop:input-schema schemas/list_queues.input.json zenloop:output-schema
    schemas/list_queues.output.json

func (ListQueues) BindAgent(a *sdk.Session) tool.Tool

func (t ListQueues) Definition() tool.Definition

func (t ListQueues) Execute(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error)

func (ListQueues) RequiresForeground() bool

func (t ListQueues) Run(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error)

type PeekMessages struct {
	// Has unexported fields.
}
    zenloop:input-schema schemas/peek_messages.input.json zenloop:output-schema
    schemas/peek_messages.output.json

func (PeekMessages) BindAgent(a *sdk.Session) tool.Tool

func (t PeekMessages) Definition() tool.Definition

func (t PeekMessages) Execute(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error)

func (PeekMessages) RequiresForeground() bool

func (t PeekMessages) Run(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error)

type Publish struct {
	// Has unexported fields.
}
    zenloop:input-schema schemas/publish.input.json zenloop:output-schema
    schemas/publish.output.json

func (Publish) BindAgent(a *sdk.Session) tool.Tool
    BindAgent returns an independent binding to the invoking runtime agent.

func (t Publish) Definition() tool.Definition

func (t Publish) Execute(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error)

func (Publish) RequiresForeground() bool

func (t Publish) Run(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error)

type Subscribe struct {
	// Has unexported fields.
}
    zenloop:input-schema schemas/subscribe.input.json zenloop:output-schema
    schemas/subscribe.output.json

func (Subscribe) BindAgent(a *sdk.Session) tool.Tool

func (t Subscribe) Definition() tool.Definition

func (t Subscribe) Execute(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error)

func (Subscribe) RequiresForeground() bool

func (t Subscribe) Run(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error)

type Unsubscribe struct {
	// Has unexported fields.
}
    zenloop:input-schema schemas/unsubscribe.input.json zenloop:output-schema
    schemas/unsubscribe.output.json

func (Unsubscribe) BindAgent(a *sdk.Session) tool.Tool

func (t Unsubscribe) Definition() tool.Definition

func (t Unsubscribe) Execute(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error)

func (Unsubscribe) RequiresForeground() bool

func (t Unsubscribe) Run(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error)
```
