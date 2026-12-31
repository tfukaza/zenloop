# ZenLoop

A Go SDK and coding harness for agents, tools, file-based skills, and subagents.
ZenLoop keeps agent histories and completed tasks available for follow-up work,
supports concurrent and background tools, and lets applications change agent
configuration while a session is running.

The repository contains two Go modules joined by `go.work`: the SDK in
`sdk/` and ZenLoop Code at the repository root.

- **[SDK](sdk/)** provides the agent runtime, recipes, workflows, skills, tools, and messaging contracts. Try the [standalone workflow example](sdk/examples/workflow).
- **[ZenLoop Code](code/)** provides project discovery, a headless coding CLI, and a supervised worker API. Its [optional broker](docs/public/code/04-guides/03-message-broker/01-run-the-message-broker.md) connects multiple Code processes over a Unix socket or authenticated HTTPS.

SDK hosts choose their resource sources and may supply any implementation of `messaging.Broker`. Code uses in-process messaging by default.

The working directory defaults to the process's current directory and can be overridden with `--cwd`. File tools accept relative and absolute paths with the process's permissions. Deploy ZenLoop in an externally restricted environment for whole-agent isolation; optional [tool sandboxing](docs/public/code/03-reference/03-tools/03-command-sandboxing.md) isolates individual commands and scripts.

Requires Go 1.26+. Local shell tools support Linux and macOS.

```sh
go build -o bin/zlc ./code/cmd/zlc
export ANTHROPIC_API_KEY=...
bin/zlc --client anthropic --model "$ZENLOOP_MODEL" \
  --tool read --prompt 'Read README.md and summarize this project.'
```

For stable macOS keychain authorization across rebuilds, follow the
[signed build setup](docs/public/code/03-reference/02-project/03-provider-credentials.md#macos-application-identity-and-updates).
Environment credentials are the default, with no keychain fallback. Optional
keychains or external LLM gateways are explicit sources, configured in `.zenloop/config.yaml`; see
[credential setup](docs/public/code/03-reference/02-project/03-provider-credentials.md). Provider model IDs are explicit. Provider tags optionally limit CLI dependencies;
the SDK selects adapters through ordinary Go imports.
Prompt caching is [enabled by default for all providers](sdk/provider/README.md#prompt-caching).

Try the [local keychain repository-report demo](docs/public/code/04-guides/04-deployment/01-local-keychain-demo.md), or review
the [deployment demonstrations](docs/.archive/deployment-demos.md) for container, external proxy,
and cross-process messaging demonstrations.

See the [documentation index](docs/README.md), [complete usage reference](docs/public/code/03-reference/01-cli.md),
[SDK examples](sdk/examples), and [roadmap](docs/plans/README.md). See the [Code broker guide](docs/public/code/04-guides/03-message-broker/01-run-the-message-broker.md) for setup and validation.

```sh
go test -race ./sdk/... ./...
go vet ./sdk/... ./...
sh scripts/check-builds.sh
```

Tests use deterministic fake models and local servers. Paid provider tests are
opt-in. The [development reference](code/README.md#development) covers live tests
and the benchmark submodule. Standalone benchmarks and research probes live
in [experiments/](experiments/).

Configuration is available through typed Go APIs and an optional `code/yaml` loader.
See [configuration APIs](docs/public/code/03-reference/02-project/01-project-configuration.md) for startup, live updates, and capability policies.

Optional MCP connections and shared deferred tools: [MCP guide](docs/public/code/03-reference/03-tools/02-mcp-configuration.md).

## Finding ADK code

| When working on | Start here |
| --- | --- |
| Sessions, tasks, and child agents | [Session construction](sdk/session.go), [session lifecycle](sdk/lifecycle.go), [task admission](sdk/admission.go), [scheduling](sdk/internal/scheduler/), [subagents](sdk/internal/subagents/) |
| Conversation history and persistence | [History](sdk/history.go), [context edits](sdk/context_editor.go), [compaction](sdk/compaction/), [checkpoints](sdk/checkpoint.go), [transcript logging](sdk/internal/transcript/) |
| Model requests and provider protocols | [Model contracts](sdk/model/), [provider adapters](sdk/provider/), [runnable provider examples](sdk/examples/providers/) |
| Tool registration and execution | [Tool contracts and implementations](sdk/tool/), [remote workers](sdk/toolworker/), [MCP](sdk/mcp/), [skills](sdk/skill/) |
| Host configuration and observability | [workflows](sdk/workflow/), [messaging](sdk/messaging/), [tracing and exporters](sdk/tracing/) |
