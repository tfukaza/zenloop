---
slug: decisions
api: sdk/provider/typesafe
---

# Native decision models

Decision models evaluate application-supplied state and return provider-specific typed answers. Call them directly from Go without starting an ADK session. You can use the resulting decision in ordinary application logic or feed it into an agent's workflow.

## Decision APIs

| API | Behavior |
| --- | --- |
| `openai.NewClient` / `typesafe.NewClient` | Configure a provider connection. |
| `SelectDecisionModel` | Selects a decision model by its provider's ID. |
| `DecisionModel.Decide` | Evaluates a provider-specific request and returns its native response. |

## Clients and model selection

OpenAI adds `SelectDecisionModel` to its existing client. TypeSafe has a separate
`sdk/provider/typesafe` client. Both accept a provider-owned `DecisionModelConfig`
and return a concrete `DecisionModel` whose `Decide` method accepts that provider's
`DecisionRequest` and returns its `DecisionResponse`.

Connections use the existing `provider.ConnectionConfig` for environment keys,
explicit credential sources, authentication callbacks, and gateways. Defaults are
`OPENAI_API_KEY` for OpenAI and `TYPESAFE_API_KEY` for TypeSafe. Creating clients
and selecting models performs no inference or credential lookup. Model IDs must
be explicit. Client settings and selected model options are snapshotted; clients
and models support concurrent use. Callers must not mutate a request during a call.
Returned mutable results belong to the caller.

## Native schemas

OpenAI uses `POST /v1/decisions`: native predicate, choice, and score questions,
text/JSON/image inputs, conversation and tool inputs, and native cache controls.
Answers retain refusals, probabilities, confidence, and provider usage.
See the [OpenAI reference](https://developers.openai.com/api/reference/resources/decisions/methods/create).

TypeSafe uses `POST /v1/systemone`: state and named Noul, Choice, Score, and Box
questions. JSON/base64 image assets can be referenced in state, instructions, or
criteria. Image and long-context features require explicit model options and are
off by default. Images and Box are experimental provider features; use a model
version that supports them. Multipart uploading is outside this adapter's scope.
See the [TypeSafe reference](https://docs.typesafe.ai/api/system-one).

Schemas, model options, and answer types remain provider-specific. There is no
universal question format and no structured-generation fallback. Raw responses
retain native fields not covered by typed projections. Missing optional values
remain distinct from explicit zero.

## State and composition

Each call supplies its complete evaluation context. The SDK retains no chat
history or decision state. Applications choose the relevant history, documents,
images, and question criteria for each call. Provider context limits apply;
the SDK does not estimate tokens or truncate state automatically.

Applications own thresholds and actions. A probability is not an authorization
or a guarantee of correctness. Combine answers with application rules, route to
an existing generation model, or return a result from an ordinary tool. Calls do
not automatically retry, continue, fall back, or execute actions. Refusals remain
native answers; transport and HTTP failures return errors. Cancellation and
existing gateway/authentication policies apply to every call.

See [the runnable decision examples](../../../../../sdk/examples/decisions/README.md) for direct
calls, decision-to-generation composition, and a tool using a captured model.
No agent registry, CLI/YAML settings, automatic routing, or new tracing hooks are
required to use these APIs.
