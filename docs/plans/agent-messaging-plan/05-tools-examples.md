# Phase 5C: Agent tools and SDK examples

Status: implemented. See the [messaging contract](../../sdk/messaging.md) and the
[runnable two-session example](../../../sdk/examples/messaging-agent/README.md).

The SDK Agent exposes Publish, Subscribe, Unsubscribe, Queues, DeleteQueue and
bounded PeekMessages. These methods borrow its registered identity and participate
in session/agent cleanup. They never expose the private consumer handle or bypass
agent authorization through trusted broker administration.

Optional sdk/messaging/tools recipes expose publish, subscribe, unsubscribe,
list_queues, peek_messages and delete_queue. Hosts select individual recipes in
Agent.Tools. A broker binding alone exposes no tools. Recipes bind
independently to the invoking runtime agent and execute only in the foreground.

Publish accepts inbox/channel identity, body and optional urgency; sender identity
is never an argument. Subscribe creates a missing channel through ordinary
ownership/quota rules. Inspection is bounded, own-inbox and nondraining. Required
positive inspection budgets cannot exceed session delivery limits. Deletion is
owner-authorized by default and unread deletion requires explicit discard: true.
Successful publication reports admission, not processing. Ordinary capacity,
authorization and lifecycle failures remain tool errors.

The credential-free Go example uses two actual SDK sessions, scripted fake
models, direct/channel publication, selected tools and composed default hooks.
It verifies retained input and manual insertion without inference, then closes
sessions before the shared broker. Run go run ./sdk/examples/messaging-agent.

This design credits Kaleado's https://github.com/Kaleado/nqueue and
https://github.com/Kaleado/nchat; attribution is also in package documentation.
No consuming tool, processing acknowledgment, retry policy, CLI chat interface,
team loader, or A2A adapter is added.

See the [frozen resource comparison](../../development/messaging-phase5-resources.md) for the
measured costs and limitations. The former fixed RAM gate is retired.
