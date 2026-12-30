# Code CLI development

## Development

The main SDK package lives under `sdk/`, alongside `sdk/agentctx`,
`sdk/workspace`, `sdk/model`, `sdk/provider`, `sdk/tool`, and `sdk/skill`.
Coding configuration, YAML parsing, and file discovery live in `code/`; the SDK
does not import that harness or its YAML parser. Private helpers live beneath their owning package.
The Code broker and client share their wire protocol in `code/internal/brokerwire/`. `code/cmd/zlc/` consumes the coding harness and SDK. Import paths
have moved without compatibility forwarding packages.

Provider registration lives in [`code/provider/`](provider/), with one
build-tagged file per company. The SDK adapters in
[`sdk/provider/`](../sdk/provider/) own the API requests and responses.

```sh
go test -race ./sdk/... ./...
go vet ./sdk/... ./...
sh scripts/check-builds.sh
```

Tests use fake models and local HTTP servers running through the real adapters.
They exercise conversation retention, tool scheduling/recovery, native metadata
replay, skills/scripts, cancellation, and vendor isolation. Run the build script
without arguments for all checks, or pass a group such as `sh scripts/check-builds.sh providers`.
CI runs `dependencies`, `providers`, `adapters`, and `examples` in parallel on Linux and macOS.

Optional live smoke tests incur vendor API charges. Set `ZENLOOP_LIVE_TESTS=1`,
set the matching provider credential, and choose models with
`ZENLOOP_OPENAI_MODEL`, `ZENLOOP_ANTHROPIC_MODEL`, `ZENLOOP_GOOGLE_MODEL`, or
`ZENLOOP_INCEPTION_MODEL`. Run the smoke tests with:

```sh
go test ./code/internal/integration -run TestLiveProviders -v
```

## Benchmark

The [permanent resource suite](../experiments/broker/RESOURCES.md) measures ZenLoop
memory, CPU, HTTP traffic, and I/O using deterministic models. It includes history
growth, idle sessions, native adapters, and Valkey controls.

```sh
python experiments/broker/resources.py --suite quick --output bin/resources-quick
```

Full runs and separate diagnostics are documented in the suite reference.

`experiments/bench/` is a git submodule pointing at
[agent-harness-resource-bench](https://github.com/tfukaza/agent-harness-resource-bench): a fake-LLM arena
that measures harness overhead for Google ADK, LangGraph, Pydantic AI, Vercel AI SDK, OpenAI Codex SDK,
Pi, and the Claude Agent SDK. ZenLoop participates as a native Go executable using its OpenAI adapter.

```sh
git submodule update --init
cat experiments/bench/README.md   # dependency setup
sh experiments/scripts/bench.sh run --scenario startup,context-ramp,tool-loop --repeats 3
sh experiments/scripts/bench.sh validate
```

See the [experiments index](../experiments/README.md) for runners and probes.
Reports worth keeping live in `experiments/bench/reports/`.
See the [memory profiling study](../docs/.archive/memory-profile.md) for the 26.7 MiB RSS
breakdown, allocation profiles, and measured optimization candidates.

The separate [messaging evaluation](../experiments/messaging/README.md) compares an
embedded queue with Valkey Streams, including client and server resource cost.
It includes a runnable demo and [resource report](../docs/.archive/messaging-backend-evaluation.md).
The SDK now provides an explicitly constructed [embedded broker](../docs/public/adk/03-reference/03-runtime/10-message-delivery.md)
through backend-neutral `messaging.Broker` and `messaging.Agent` interfaces:

```sh
go run ./sdk/examples/messaging
```

The [example](../sdk/examples/messaging/main.go) covers direct publication, non-draining
inspection, failed/successful saves, named broadcasts, membership, and owner deletion.
SDK hosts opt in to messaging explicitly. The [Code broker](../docs/public/code/04-guides/03-message-broker/01-run-the-message-broker.md)
supports direct inboxes and shared channels for Code backends that connect over
a private Unix socket or authenticated HTTPS. See the [historical Garden resource report](../docs/.archive/zengarden-channels-evaluation.md) for earlier measurements.

The subsequent [integrated SDK resource evaluation](../docs/.archive/zengarden-integrated-evaluation.md)
evaluates 792 valid macOS/Linux trials with providers, histories, tools and real
delivery. Delivery formatting allocates substantially less. The permanent suite
now flags clients above a 32 MB RSS target; ZenLoop has no process RAM cap.
The [channel contracts](../docs/public/adk/03-reference/03-runtime/10-message-delivery.md)
describe the standalone broker's current behavior.
