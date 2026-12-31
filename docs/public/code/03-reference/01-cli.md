---
slug: harness/cli
aliases:
  - usage
---

# CLI command reference

Use `zlc` to run a headless task, execute a project definition, or start a supervised Code worker. Commands discover configuration from the working directory unless you set `--cwd`. A headless task accepts `-p` or reads stdin. CLI output goes to stdout and diagnostics go to stderr.

## Commands

| Command | What it does |
| --- | --- |
| `zlc -p TEXT` | Starts a standalone task. Without `-p`, reads its assignment from stdin. |
| `zlc definitions` | Lists the project's agent, team, and workflow definitions. |
| `zlc run` | Runs an agent, team, workflow, or definition file. |
| `zlc runs list`, `inspect`, `wait`, `cancel` | Manages saved or hosted definition runs. Waiting and cancellation require a worker. |
| `zlc sessions` | Lists saved session IDs for a project. |
| `zlc resume --session ID -p TEXT` | Continues a saved session using its configuration. |
| `zlc serve` | Starts a supervised worker on a loopback address. |
| `zlc settings inspect`, `reload` | Inspects project or agent settings, or reloads one hosted agent. |
| `zlc auth status`, `login`, `authorize`, `logout` | Inspects credential presence and manages local keychain entries. |
| `zlc providers` | Lists the compiled providers. |
| `zlc banner` | Previews the animated wordmark. |

## Task flags

| Flag | Behavior |
| --- | --- |
| `-p`, `--prompt` | Sets the task text and takes precedence over stdin. Empty prompts and positional task text are rejected. |
| `--cwd` | Sets the project directory. Defaults to the process working directory. |
| `--client`, `--model` | Override the configured client and model ID. Code infers the client when exactly one is configured. |
| `--tool` | Replaces the configured root tool list. Repeat to select several tools, or pass `--tool=''` to clear it. |
| `--system-prompt` | Replaces Code's base instructions. The working directory is added by the SDK. |
| `--system-prompt-section` | Selects startup catalog sections for the root. Repeat to select several, or pass `--system-prompt-section=''` to clear the configured list. |
| `--base-url` | Overrides the selected provider's API root. |
| `--save` | Persists the session for a later `resume`. |
| `--transcript-dir` | Records original messages and edits in a separate transcript. |
| `--json` | Writes a machine-readable result, including errors and partial statistics on task failure. |
| `--verbose` | Logs model and tool activity to stderr. |
| `--enable-model-runs` | Approves configured model-triggered run grants at startup. |
| `--sandbox`, `--sandbox-image`, `--sandbox-tool` | Select and configure an optional command sandbox. |
| `--tool-container`, `--mcp-connectors` | Select a trusted offline tool image or an operator-provided connector manifest. |

| Limit flag | Default |
| --- | --- |
| `--max-model-calls` | 32 per task |
| `--max-concurrent-tools` | 4 per task |
| `--max-background-tools` | 4 per session |
| `--max-subagents` | 16 per session |
| `--max-output-tokens` | 4,096 per response |
| `--model-timeout` | 120 seconds per request |
| `--tool-timeout` | 60 seconds per call |

## Build the CLI

Build from the repository root with Go 1.26+. The default build includes the provider adapters. Use provider build tags to select a subset. To check compiled support, run `zlc providers`.

```sh
go build -o bin/zlc ./code/cmd/zlc
go build -tags 'zenloop_openai,zenloop_anthropic' -o bin/zlc ./code/cmd/zlc
bin/zlc providers
```

Tags include `zenloop_openai`, `zenloop_anthropic`, `zenloop_google`, `zenloop_inception`, and `zenloop_openrouter`. Add `zenloop_sandbox_docker` to compile the Docker command sandbox. Use the [signed build setup](02-project/03-provider-credentials.md#macos-application-identity-and-updates) for stable keychain access across macOS rebuilds.

## Task a prompt

Set the provider credential and choose an explicit model ID. This task enables only the file reader:

```sh
bin/zlc --client openai --model "$ZENLOOP_MODEL" \
  --tool read -p 'Read README.md and summarize the project.'
```

For stdin, omit `-p`. A failed task exits with status 1. See [provider credentials](02-project/03-provider-credentials.md) for named clients, keychains, and gateways.

## Save and continue a session

```sh
bin/zlc --cwd /path/to/project --save -p 'Review the test suite'
bin/zlc sessions --cwd /path/to/project
bin/zlc resume --cwd /path/to/project --session SESSION_ID -p 'Summarize your findings'
```

A saved task reports its ID in `session_id` with `--json`, or on stderr with text output. Code stores a private journal for each saved session under the project state directory. Set `ZENLOOP_STATE_DIR` to an absolute path to override the state root. One process owns each project store. For a project owned by `zlc serve`, inspect and restore sessions through its authenticated API.

After a crash, unfinished tasks and accepted inputs that had yet to run are marked interrupted. Restore the saved session, then submit a new assignment. Sandbox bindings selected with `--sandbox` require an unsaved standalone run. Sessions that need server-provided project messaging tools can resume through `zlc serve`.

## Hibernate idle conversations

Set `session.idle_hibernate_after` to a duration such as `5m` in the project configuration. The default is disabled. An idle durable session releases its in-memory conversation and request cache while keeping its identity and inbox. An eligible message or new assignment reloads committed context. If loading fails, inspect `residency_error` and the pending input through the worker API.

## Inspect definitions and fork conversations

Use `zlc definitions --cwd /path/to/project --json` or the worker's `GET /api/v1/definitions` endpoint to see the resolved catalog. To fork a conversation, send an empty JSON object to `POST /api/v1/sessions/{id}/agents/{agent}/fork`. Assign work to the idle child explicitly. A model with `fork_agent` can start a child from before its current tool batch. The child owns its history and inbox.

## Run a workflow

Use `zlc run` for an explicit agent, team, or workflow declaration. Teams start their required roles and return the lead's result once members settle.

| Flag | Behavior |
| --- | --- |
| `--agent`, `--team`, `--workflow`, `--file` | Select exactly one named definition or project-relative definition file. |
| `-p`, `--inputs` | Sets the `assignment` input or supplies named values as a JSON object. |
| `--save`, `--json` | Persists a standalone run or prints one final JSON result. |
| `--worker`, `--idempotency-key` | Starts a hosted run. Both flags are required. Authenticate with `ZLC_WORKER_TOKEN`. |
| `--detach` | Returns after a hosted run is admitted. |

```sh
zlc run --workflow review -p 'Fix the failing tests' --save --json
zlc runs list
zlc runs inspect RUN_ID
```

With a worker, use `zlc runs list --worker URL` or `zlc runs inspect --worker URL RUN_ID`. Use the same argument order for `wait` and `cancel`. Hosted runs persist automatically. An identical submission with the same idempotency key returns the original run. Disconnecting a waiter leaves the run active. Worker restart marks unfinished runs interrupted and retains committed outcomes and sessions.

Run exit codes are 0 for success, 2 for an exhausted repeat, 1 for failure, and 130 for cancellation or interruption.

<span id="three-reviewer-workflow"></span>

Follow the [three-reviewer workflow](../04-guides/01-three-reviewer-workflow.md) for a complete example. Project configuration covers [workflow inputs](02-project/01-project-configuration.md#workflow-inputs) and [model-triggered runs](02-project/01-project-configuration.md#start-a-run-from-an-agent).

## Serve a project

Start `zlc serve --cwd /path/to/project --listen 127.0.0.1:0` under a supervisor. Send a JSON line with a random `token` to stdin and keep stdin open for the worker's lifetime. The first stdout line reports API version 1 and the loopback URL. Use the worker and Go client from the same ZenLoop revision.

| Flag | Behavior |
| --- | --- |
| `--listen` | Loopback IP and port. Defaults to `127.0.0.1:0` for an available port. |
| `--broker-namespace`, `--broker-socket` | Joins a shared broker over a private Unix socket. |
| `--broker-endpoint`, `--broker-ca`, `--broker-cert`, `--broker-key` | Joins over authenticated HTTPS instead of a socket. Still requires the namespace. |
| `--enable-model-runs` | Approves configured grants when the worker starts. |

Use the URL and token with `code/client.New`. The client exposes session inspection, task startup, message receipts, run controls, and SSE state invalidations. Reread authoritative state on reconnect. Agent records report the lifecycle in `state`. The optional `task` contains the latest assignment ID and, once it ends, its outcome. The [worker client example](../../../examples/worker-client/main.go) reads `ZENLOOP_WORKER_URL` and `ZENLOOP_WORKER_TOKEN`.

| Worker route | Go client method |
| --- | --- |
| `POST /api/v1/runs` with `Idempotency-Key` | `StartRun` |
| `GET /api/v1/runs` | `Runs` |
| `GET /api/v1/runs/{run}` | `Run`, `WaitRun` |
| `POST /api/v1/runs/{run}/cancel` | `CancelRun` |

## Offline execution tools

Command isolation is opt-in. Use [command sandboxing](03-tools/03-command-sandboxing.md) for per-call command isolation, or select an image with `--tool-container` for managed offline execution tools. The latter mode keeps model calls in the Code host. See the [container deployment guide](../04-guides/04-deployment/02-container-deployment.md#managed-offline-tool-containers) for setup.

## Preview the logo

Run `zlc banner` for the animation or `zlc banner --interactive` to draw in the sand with the mouse or arrow keys. Press `q` or Ctrl-C to exit. Interactive mode requires a color terminal on Linux or macOS.

## Development

See [CLI checks](../../../../code/README.md#development) for build and test commands and [benchmarks](../../../../code/README.md#benchmark) for resource experiments.
