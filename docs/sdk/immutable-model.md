# Conversation history

Messages, requests, tool calls, and tool results use immutable wrappers constructed from input values. Independent projections prevent application changes from corrupting stored histories. The working conversation and optional transcript are separate: editing context changes future requests, while transcript logs retain original events. Transcript files do not imply supported restart recovery.

For a runnable example, see [Work with a session](session-guide.md#inspect-the-conversation).

Model requests, messages, tool calls/results, definitions, JSON, and provider
replay are immutable values. Public inspection shares these values safely;
construction uses explicit `*Input` types. This is a complete API cutover.

```go
message := model.NewMessage(model.MessageInput{
    Role: model.User,
    Text: "Inspect the repository.",
})
request := model.NewRequest(model.RequestInput{
    SystemPrompt: "Work carefully.",
    Messages: []model.Message{message},
})
prepared, err := sdk.NewPreparedRequest(selectedModel, request)
if err != nil {
    return err
}
for _, entry := range prepared.Request().Messages().All() {
    fmt.Println(entry.Role(), entry.Text())
}
```

`List[T]` exposes `Len`, `At`, `All`, and immutable `Slice` views. Messages expose
`Role()`, `Text()`, `Reasoning()`, `ToolCalls()`, `ToolResults()`, and `Replay()`.
Raw arguments and tool data expose immutable `model.JSON`: `String`, `Len`,
`Present`, `Valid`, `Equal`, `Decode`, and `WriteTo`. Its constructors retain
exact JSON bytes, including numeric lexemes; consumers decide when invalid
syntax should become an error. JSON serialization returns independently owned
bytes. `Present` distinguishes absent data from present empty data.

Construction freezes supplied mutable data once. Replacing caller slice entries,
changing input bytes/schema maps, or modifying an explicit input cannot change
retained requests or histories. `ToolResult.Error()` and `Work()` return scalar
metadata by value; `HasError()` and `HasWork()` distinguish absence from a present
zero value.

```go
input := request.Input()
replacement := input.Messages[0].Input()
replacement.Text = "Inspect the tests first."
input.Messages[0] = model.NewMessage(replacement)
next := model.NewRequest(input)
// request still contains the original text.
_ = next
```

`Input()` is the explicit allocation boundary for editing. Request inputs copy
message/tool order while retaining immutable values. Message inputs copy their
sequence headers; tool-call/result inputs return owned JSON bytes. Tool-definition
inputs decode owned schemas using `json.Number`, preserving large integers and
number lexemes when rebuilt. `NewToolDefinition` returns an error for schemas
that cannot be represented as JSON.

`RequestInput.RequestOnlyMessages` holds a temporary suffix separately from
retained `Messages`. `Request.Messages()` returns both in wire order;
`Request.RequestOnlyMessages()` exposes the suffix. `Input()` preserves that
classification, and request equality includes it. Context editing and compaction
preserve temporary notices without retaining them in history. See
[prompt caching](prompt-caching.md) for the provider breakpoint behavior.

Views and cursors keep their backing data alive. A sliced list also shares its
original sequence storage; collect selected values into a new construction input
when the goal is to release the rest of a large history.

`PreparedRequest.Request()` returns its immutable view directly and retains the
request-specific token-count cache. Native counting and generation receive the
same frozen request. An older request remains unchanged after later history
append, reorder, removal, replacement, or session shutdown.

`Session.History()` returns `List[model.Message]`. `ContextWindow` exposes `Len`,
`At`, and `All`; each `ContextMessage` contains scalar identity/kind metadata and
an immutable model message. Construct a replacement with
`NewContextWindow(ContextWindowInput{Messages: entries})`, then apply it through
an active editor. Editors continue to validate IDs and complete tool pairs.
Message/unit cursors retain fixed immutable order and return immutable payloads.
History/window capture can allocate message-order headers; it does not copy the
accumulated JSON payload. Callbacks use the same read-only history/request values.

Native continuation data uses `model.Replay`, containing provider/model/endpoint
scope and ordered immutable JSON blocks. Built-in adapters populate it and reject
or translate incompatible scope through the existing provider-switch/reset
rules. Ordinary replay retains signatures, unknown native fields, block order,
and number lexemes. Explicit builders forward the immutable replay token.
Conversation JSON and transcripts continue to omit native replay; they are not
an agent snapshot format.

The compaction policy compares immutable request prefixes and windows directly.
Its local estimate uses raw data sizes and approximate metadata framing rather
than constructing tool envelopes just to measure their lengths. Estimates remain
labeled estimated, opaque replay remains unguessed, and the existing native-count
threshold, usage accounting, cancellation, and context-reset requirements apply.
