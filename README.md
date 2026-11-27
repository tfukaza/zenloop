# Zenloop

A Go SDK and coding harness for agents, tools, file-based skills, and subagents.
Zenloop keeps agent histories and completed tasks available for follow-up work,
supports concurrent and background tools, and lets applications change agent
configuration while a session is running.

The product packages are:

- **`sdk/`** — the agent runtime, providers, tools, skills, workspace, and messaging interfaces.
- **`code/`** — the coding harness, automatic `.zenloop/` discovery, and `code/cli`.
- **`ui/`** — the optional SolidJS browser workspace and `ui/cli` (`zlc-ui`); see [UI setup](ui/README.md).
- **`garden/`** — **Zenloop Garden**, the optional local messaging service in its own Go module, with `garden/cli`.

Go applications import only the packages they use. The SDK does not depend on
coding configuration, YAML discovery, or Garden. Garden starts only when explicitly enabled and owns its configured Valkey process.

The working directory defaults to the process's current directory and can be overridden with `--cwd`. File tools accept relative and absolute paths with the process's permissions. Deploy Zenloop in an externally restricted environment for whole-agent isolation; optional [tool sandboxing](docs/sandbox-execution.md) isolates individual commands and scripts.

Requires Go 1.26+. Local shell tools support Linux and macOS.

```sh
go build -o bin/zlc ./code/cli
export ANTHROPIC_API_KEY=...
bin/zlc --client anthropic --model "$ZENLOOP_MODEL" \
  --tool read --prompt 'Read README.md and summarize this project.'
```

For stable macOS keychain authorization across rebuilds, follow the
[signed build setup](docs/credentials.md#macos-application-identity-and-updates).
Environment credentials are the default, with no keychain fallback. Optional
keychains or external LLM gateways are explicit sources, configured in `.zenloop/config.yaml`; see
[credential setup](docs/credentials.md). Provider model IDs are explicit. Provider tags optionally limit CLI dependencies;
the SDK selects adapters through ordinary Go imports.
Prompt caching is [enabled by default for all providers](docs/prompt-caching.md).

Try the [local keychain repository-report demo](docs/deployment-local.md), or review
the [deployment roadmap](docs/deployment-demos.md) for container, external proxy,
and Garden messaging demonstrations.

See the [documentation index](docs/README.md), [complete usage reference](docs/usage.md),
[SDK examples](examples), and [roadmap](SPEC.md). Garden setup and its separate
validation commands are in [garden/README.md](garden/README.md).

```sh
go test -race ./...
go vet ./...
sh scripts/check-builds.sh
```

Tests use deterministic fake models and local servers. Paid provider tests are
opt-in. The [development reference](docs/usage.md#development) covers live tests
and the benchmark submodule.

Configuration is available through typed Go APIs and an optional `code/yaml` loader.
See [configuration APIs](docs/configuration.md) for startup, live updates, and capability policies.

Optional MCP connections and shared deferred tools: [MCP guide](docs/mcp.md).
