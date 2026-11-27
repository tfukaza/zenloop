# Provider-backed documentation examples

These are complete provider-backed programs. Introductory programs use one OpenAI client and one model. From the repository root, configure `OPENAI_API_KEY` , then run `go run ./examples/docs/first-agent`.

Advanced `models` and `providers` programs demonstrate switching models from one provider and across OpenAI/OpenRouter. Set `ZENLOOP_MODEL` and `ZENLOOP_NEXT_MODEL`; the latter also needs `OPENROUTER_API_KEY`. They explicitly clear context between independent tasks. See [advanced model selection](../../docs/provider-authentication.md#multiple-models-from-one-provider).

Examples cover first-agent, tools, callbacks, team, skills, history, update, structured, files, background, harness, garden, and progress. The skills program loads the checked-in SKILL.md; run it from the repository root. The Garden program additionally requires `GARDEN_SOCKET` pointing to a running service in namespace `demo`. It registers `docs-review-lead`; avoid running duplicate copies against the same broker simultaneously.

Compile all programs without making provider requests:

```sh
go test ./examples/docs/... -run '^$'
```

Running them makes provider requests. Text, tool decisions, and model-call counts can vary. The examples pass `"gpt-6.1-sol"` directly to the provider configuration, with `ReasoningEffort: "high"` beside it. Session construction uses `sdk.NewSession(ctx, root, config)`; the root definition is not part of `SessionConfig`. Change that string to use another model. Ctrl-C cancels backend work, and deferred cleanup uses a separate bounded context to join shutdown.

The progress example registers native tracing processors, records tool/turn/task activity, and keeps its root idle after the answer. Ctrl-C cancels the backend and `Session.Wait` joins shutdown. Set `DeleteOnTaskEnd: true` before construction to make the root disposable.
