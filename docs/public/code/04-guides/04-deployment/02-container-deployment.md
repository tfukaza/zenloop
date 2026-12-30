---
slug: deployment-container
api: code/toolcontainer
---

# Container deployment

Run ZenLoop Code in Docker or use a managed tool container for offline execution.

Build a Docker image, mount a copy of the example repository, and run a Code task with an Anthropic credential from the environment. The result and transcript are available on the host afterward.

```text
Shell / CI secret store → container environment → Code → Anthropic
                                                  ↕
                                     writable copied workspace
                                                  ↓
                                     transcripts + host report
```

## Build and run

Use a local Linux Docker Engine or macOS Docker Desktop with Linux containers,
Python 3.9+, and an explicit Anthropic model. Remote Docker daemons and Windows
hosts are not qualified: bind mounts refer to the daemon's filesystem.

From the repository root:

```sh
docker build -f code/Dockerfile -t zenloop-code:demo .
# Supply ANTHROPIC_API_KEY through your shell or CI secret store first.
export ZENLOOP_MODEL='YOUR_ANTHROPIC_MODEL_ID'
ZENLOOP_LIVE_TESTS=1 python3 -m docs.examples.deployment.container.container_demo \
  --image zenloop-code:demo --model "$ZENLOOP_MODEL" \
  --output bin/deployment-container/run-001
```

No key is needed during build. The build context allows only Go manifests and
Code/SDK sources and their shared HTTP body helper. The image contains a CGO-free Anthropic CLI and CA certificates.
The runner uses an existing image; it never builds or pulls implicitly.

Each run creates a private fresh artifact directory, mounts its workspace at
`/workspace` and transcripts at `/artifacts`, and runs with the host UID/GID.
Both mounts are writable. The report task should leave the fixture unchanged;
validation checks this behavior, rather than enforcing a read-only permission.
Only `read`, `glob`, and `search` are offered to the model. No host home, keychain,
or Docker socket is mounted. No CPU/RAM cap or network allowlist is installed.

The generated config selects `credentials.anthropic.source: env` with variable
`ANTHROPIC_API_KEY`; there is no keychain fallback. The key is forwarded with
`--env ANTHROPIC_API_KEY`, not a key-valued argument. The prompt enters stdin.
Budgets match tier 1: six model calls, 1,200 output tokens per response,
45 seconds per request, and a default 180-second overall runner timeout.

## Credentials and tool exposure

Environment delivery is common in CI, but the application receives the secret.
ZenLoop uses it for HTTP authentication without adding it to the prompt.
Developers must review every enabled tool: shells inherit process environment,
and Linux process files such as `/proc/self/environ` may expose it even through
file tools. Absolute file paths are supported. A writable checkout is not the
cause of this exposure; a read-only checkout would not prevent it.

Keep secrets out of repository files, prompts, and command arguments. Do not
print the environment or enable shell tracing around secret handling. Docker
administrators can inspect container environment values. Raw provider errors,
tool output, and transcripts may contain secrets: inspect artifacts before sharing.
Tests check ordinary execution, not a general secret-redaction guarantee.

Docker recommends [mounted secrets](https://docs.docker.com/compose/how-tos/use-secrets/)
for sensitive runtime values. A mount avoids storing the secret as container
environment metadata, but authorized application code can still read it. This demo
specifically exercises environment credentials; tier 3 will keep upstream keys
at an independent proxy. See [credential contracts](../../03-reference/02-project/03-provider-credentials.md).

## CI example

Use your CI secret store, scope the key to the live step, and restrict which jobs
receive it. This example assumes a trusted checkout and Python/Docker installed:

```yaml
- run: docker build -f code/Dockerfile -t zenloop-code:demo .
- name: Live repository report
  env:
    ANTHROPIC_API_KEY: ${{ secrets.ANTHROPIC_API_KEY }}
    ZENLOOP_MODEL: ${{ vars.ZENLOOP_MODEL }}
    ZENLOOP_LIVE_TESTS: '1'
  run: >-
    python3 -m docs.examples.deployment.container.container_demo --image zenloop-code:demo
    --model "$ZENLOOP_MODEL" --output "$RUNNER_TEMP/repository-report"
```

Do not grant production credentials to untrusted pull-request workflows. Normal
ZenLoop CI uses a synthetic key and scripted HTTP responses, not this paid step.

## Evidence, failures, and cleanup

Inspect `run.json` for image ID, host/image platform, model, and credential source;
`result.json` and `stderr.log` for execution; `transcripts/` for actual tool
results; and `validation.json` for the outcome and elapsed time. `report.md` is
created only after validation passes. The same read coverage, file-content,
call identity, final-answer, and calculation checks as tier 1 apply.

Missing/empty keys fail before starting a container. Authentication errors,
provider failures, timeouts, and invalid reports exit nonzero with evidence.
Existing output directories are never reused. On normal exit or Ctrl-C the
runner explicitly removes its named container. Process termination, a host crash, or a forced kill may
prevent cleanup; remove only the container name recorded in that run's metadata.
Remove the chosen output directory and, optionally, `docker image rm
zenloop-code:demo` when finished. Neither operation revokes provider credentials.

## Deterministic qualification

```sh
ZENLOOP_DOCKER_TESTS=1 ZENLOOP_CODE_IMAGE=zenloop-code:demo \
  python3 -m unittest docs.examples.deployment.container.test_container_demo -v
```

These tests use a short-lived host HTTP server with synthetic credentials only.
It binds for container access through `host.docker.internal`/`host-gateway`;
no real provider is contacted. Networking failures fail the opted-in suite.
They exercise native requests, real tools, writable mounts, failure evidence,
and cleanup. Ubuntu CI runs this suite with Docker enabled. Platform qualification
and live-provider success are separate claims; a scripted report measures harness
behavior, not model quality. No paid run is implied by deterministic success.

Verified locally: Docker Desktop Engine 29.5.2, Linux arm64 containers on macOS,
with the deterministic suite. Linux amd64 is covered by the dedicated CI job but
is not claimed as locally verified. No live-provider run has been performed.

## Managed offline tool containers

Rebuild the tool worker image when upgrading to scoped file access. Each file
tool call carries its caller’s workspace policy over the authenticated worker
connection. File tools and nested coding-tool calls inside the container use
the same assignments and managed-path protection as host file tools.


Use a local Docker daemon on Linux or macOS. Build the tool image for the
same ZenLoop checkout as the host executable.

```sh
docker build -t zenloop-tool-worker:local -f code/toolcontainer/Dockerfile .
zlc --cwd . --tool-container zenloop-tool-worker:local -p 'Review this checkout'
zlc run --cwd . --tool-container zenloop-tool-worker:local --workflow review
```

The same flag works with `zlc serve` and applies to all of that worker's
sessions and runs. Use `zlc resume` with the original image for a saved
offline session. A model-launched team or workflow shares the caller's
container. Its history remains inspectable after the caller closes. Closing
the container stops all its processes. Canceling a Bash or Python call stops
its process group. A process that explicitly detaches can live until the
container closes.

The container can write directly to the project. Keep credentials and local
service sockets outside that checkout. Model requests run on the host using
the provider routes and credential references approved from YAML at startup.
Tool containers have no outbound network. Configure a stdio program provided by
the image or workspace. The worker starts it inside the container during catalog
discovery. It inherits the container environment and literal variables declared
for that server, so keep host credentials out of its YAML. See
[tool call workers](../../../adk/03-reference/03-runtime/12-worker-execution.md) for lifecycle, MCP placement, and boundaries. For an external service, use a
[gateway-backed MCP connector](../02-gateway-backed-connectors.md) in a separate container.

To extend the image, add dependencies before building the image. For compiled
extensions, use a Go worker entrypoint that calls
`worker.Serve(ctx, os.Stdin, os.Stdout, extensions)` with
`worker.Extensions` from `code/toolcontainer/worker`. Copy that worker to
`/usr/local/bin/zlc-tool-worker` in the derivative and retain
`/usr/local/bin/zlc-tool-runner`. Enable the registered tool and skill names
in project YAML. Keep stdout reserved for the worker protocol. Compiled skill
extensions supply inline instructions and may register scripts.
