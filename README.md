# Zenloop

A Go SDK and coding harness for agents, tools, file-based skills, and subagents.
Zenloop keeps agent histories and completed tasks available for follow-up work,
supports concurrent and background tools, and lets applications change agent
configuration while a session is running.

The repository contains two Go modules joined by `go.work`: the SDK in
`sdk/` and Zenloop Code at the repository root.

- **[SDK](sdk/)** provides the agent runtime, recipes, workflows, skills, tools, and messaging contracts. Try the [standalone embedding example](sdk/examples/embedding).
- **[Zenloop Code](code/)** provides project discovery, the [browser workspace](code/ui/README.md), and the coding CLI. Its [optional broker](docs/code/broker.md) connects multiple Code processes over a Unix socket or authenticated HTTPS.

SDK hosts choose their resource sources and may supply any implementation of `messaging.Broker`. Code uses in-process messaging by default.

The working directory defaults to the process's current directory and can be overridden with `--cwd`. File tools accept relative and absolute paths with the process's permissions. Deploy Zenloop in an externally restricted environment for whole-agent isolation; optional [tool sandboxing](docs/code/sandbox-execution.md) isolates individual commands and scripts.

Requires Go 1.26+. Local shell tools support Linux and macOS.

```sh
go build -o bin/zlc ./code/cmd/zlc
export ANTHROPIC_API_KEY=...
bin/zlc --client anthropic --model "$ZENLOOP_MODEL" \
  --tool read --prompt 'Read README.md and summarize this project.'
```

For stable macOS keychain authorization across rebuilds, follow the
[signed build setup](docs/code/credentials.md#macos-application-identity-and-updates).
Environment credentials are the default, with no keychain fallback. Optional
keychains or external LLM gateways are explicit sources, configured in `.zenloop/config.yaml`; see
[credential setup](docs/code/credentials.md). Provider model IDs are explicit. Provider tags optionally limit CLI dependencies;
the SDK selects adapters through ordinary Go imports.
Prompt caching is [enabled by default for all providers](docs/sdk/prompt-caching.md).

Try the [local keychain repository-report demo](docs/code/deployment-local.md), or review
the [deployment roadmap](docs/plans/deployment-demos.md) for container, external proxy,
and cross-process messaging demonstrations.

See the [documentation index](docs/README.md), [complete usage reference](docs/code/usage.md),
[SDK examples](sdk/examples), and [roadmap](docs/plans/roadmap.md). See the [Code broker guide](docs/code/broker.md) for setup and validation.

```sh
go test -race ./sdk/... ./...
go vet ./sdk/... ./...
sh scripts/check-builds.sh
```

Tests use deterministic fake models and local servers. Paid provider tests are
opt-in. The [development reference](docs/code/usage.md#development) covers live tests
and the benchmark submodule. Standalone benchmarks and research probes live
in [experiments/](experiments/).

Configuration is available through typed Go APIs and an optional `code/yaml` loader.
See [configuration APIs](docs/code/configuration.md) for startup, live updates, and capability policies.

Optional MCP connections and shared deferred tools: [MCP guide](docs/code/mcp.md).
