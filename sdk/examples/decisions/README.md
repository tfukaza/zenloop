# Standalone native decisions

Run from the repository root with credentials and explicit model IDs. These
programs make paid provider requests when run; building them makes no calls.

```sh
export TYPESAFE_API_KEY=...
export DECISION_MODEL=jev-1.14.0
go run ./sdk/examples/decisions/typesafe

export OPENAI_API_KEY=...
export DECISION_MODEL=gpt-6-luna
export GENERATION_MODEL=gpt-6.1-sol
go run ./sdk/examples/decisions/openai
```

The TypeSafe example evaluates a ticket directly. The OpenAI example invokes an
ordinary tool that captures a selected decision model, then generates a reply
using the same provider client. Neither program creates an agent session. The
tool can also be registered in an agent's `Tools` list without runtime changes.
Thresholds, routing, and handling of refused or uncertain decisions belong to
the application. Example model IDs reflect the documented providers; availability
may depend on your account.
