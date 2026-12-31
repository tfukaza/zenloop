# ZenLoop examples

| Use case | Example |
| --- | --- |
| Embed the Code harness in a Go program | [Coding harness](harness/README.md) |
| Deliver a message to an agent through the Code broker | [Broker client](broker/README.md) |
| Submit an assignment to a local Code worker | [Worker client](worker-client/README.md) |
| Invoke trusted Go tools from a Docker-isolated Python runner | [Command sandbox](sandbox/README.md) |
| Run Code with a keychain, container, gateway, or broker | [Deployment examples](deployment/README.md) |

## SDK programs

The introductory [SDK examples](../../sdk/examples/) use one OpenAI client and
one model. From the repository root, configure `OPENAI_API_KEY` and run
`go run ./sdk/examples/first-agent`.

The `providers` program changes a session's model from OpenAI to OpenRouter. Set `ZENLOOP_MODEL`, `ZENLOOP_NEXT_MODEL`, and `OPENROUTER_API_KEY` as well. It explicitly clears context between its two independent tasks. See [advanced model selection](../public/adk/03-reference/02-models/02-provider-authentication.md#multiple-models-from-multiple-providers).

The provider-backed SDK programs are `first-agent`, `tools`, `team`,
`retained-team`, `guide-skills`, `history`, `update`, `structured`,
`background`, `progress`, `providers`, the single-provider `providers/<vendor>`
commands, and `decisions/<vendor>`. The `guide-skills` program loads the
`SKILL.md` stored beside its source.

The remaining programs in `sdk/examples/` use a deterministic model or no model and need no credentials: `bundled-skills`, `callbacks`, `edit`, `identities`, `images`, `mcp`, `messaging`, `messaging-agent`, `toolworker`, `tracing`, and `workflow`.

Compile all programs without making provider requests:

```sh
go test ./sdk/examples/... ./docs/examples/... -run '^$'
```

Provider-backed examples send inference requests. Text, tool decisions, and
model-call counts can vary. Quickstart uses `gpt-5-mini` with default generation
settings. Other examples show explicit reasoning settings and signal-aware
shutdown. Session construction takes the root definition as a separate argument
to `sdk.NewSession`.

The progress example registers native tracing processors, records tool/turn/task activity, and keeps its root idle after the answer. Ctrl-C cancels the backend and `Session.WaitClosed` joins shutdown. Set `RunEnd: agentctx.RunEndDelete` before construction to make the root disposable.
