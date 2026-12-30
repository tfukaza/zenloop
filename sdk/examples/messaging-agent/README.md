# SDK messaging example

Run from the repository root:

```sh
go run ./sdk/examples/messaging-agent
```

Two real SDK sessions share an explicitly constructed embedded broker. Scripted
models issue selected `subscribe`, `send_dm`, `publish`, and `peek_messages` tool calls without
network inference, credentials, or cost. The scripted lead sends by agent ID
and broadcasts by channel ID. The host creates the channel with the receiver as its first subscriber, inspects pending input, and explicitly
inserts it into retained history before starting the receiver's model task.

Idle inbox wakeups are disabled in this example. Active tasks still receive messages
at safe boundaries. Agent delivery callbacks are supplied through each definition's
`Callbacks` and delegate to the exported defaults; shared captures must be safe
across agents. Publication success means admission, and a
successful history save precedes consumption acknowledgment. `PeekMessages` never
drains. Channel ownership and ordinary deletion/discard rules still apply.

Close sessions before the host-owned broker. Session shutdown cancels and joins
owned work; it does not close the shared broker. This example uses bounded cleanup
contexts and reports cleanup failures through its exit status.

The independently implemented queue design credits
[Kaleado's nqueue](https://github.com/Kaleado/nqueue) and
[nchat](https://github.com/Kaleado/nchat).
