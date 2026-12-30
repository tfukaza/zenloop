---
slug: sdk/architecture/session-context
---

# Session context

A session gives one agent a place to keep its working conversation across tasks. The application can submit a follow-up to the same session and the agent can build on earlier messages. Child sessions keep their own conversations so a specialist's tool calls do not fill the lead agent's context window.

## Conversation history

The ADK records task instructions, model responses, and tool results in the session. It uses the working context window to build the next model request. Context management can remove or compact older material as the conversation grows. It preserves complete tool exchanges so the model sees results alongside the calls that produced them.

## Warm token caches

A provider can reuse an unchanged beginning of a model request while its prompt cache is warm. Appending a message or tool result can preserve that prefix and lower input costs. Changing early instructions or compacting the conversation can make the next request cold.

In routing experiments, appending catalog updates cost 84–89% less on the first request after each change than rewriting the leading instructions. After compaction, the first requests were cold and the follow-ups hit in both layouts. A separate 500k-token probe showed why update placement also matters for correctness. Both appended updates hit the cache, but only the developer-role update selected the new routing IDs.

Long tool calls can outlast the cache. In a direct Anthropic API pilot, one zero-output refresh at minute four kept a five-minute cache warm through a six-minute tool wait across prefixes from 10k to 800k tokens. The refresh and resume together cost 89–92% less than a cold resume, or 45–46% less with the initial cache write included. The pilot used a fixed cache breakpoint and left automatic warming of live ADK sessions untested.

## Application state

The host can attach shared application state to the Go context supplied when it creates the root session. Child sessions have derived contexts and can read those values from callbacks and in-process tools. The application owns and synchronizes any mutable state it shares this way.

For example, the host can keep a count of completed reviews in shared Go state. To let a model use that count, the application can expose it through a tool or supply it as context for a request.

[Shared application state in callbacks](../../03-reference/03-runtime/08-agent-callbacks.md#shared-application-state)
