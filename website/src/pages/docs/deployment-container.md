---
layout: ../../layouts/Docs.astro
title: "Deployment container"
---

# Deployment container


## Code container with environment credentials

Tier 2 of the [deployment roadmap](https://github.com/tfukaza/zenloop/blob/main/docs/deployment-demos.md) runs the whole Code CLI
in one Docker container. It uses the same Stock repository and report checks as
the [local demo](https://github.com/tfukaza/zenloop/blob/main/docs/deployment-local.md). Garden and a credential proxy are not involved.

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
docker build -f containers/code/Dockerfile -t zenloop-code:demo .
## Supply ANTHROPIC_API_KEY through your shell or CI secret store first.
export ZENLOOP_MODEL='YOUR_ANTHROPIC_MODEL_ID'
ZENLOOP_LIVE_TESTS=1 python3 scripts/container_demo.py \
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
Zenloop uses it for HTTP authentication without adding it to the prompt.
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
at an independent proxy. See [credential contracts](/docs/harness/deployment/).

## CI example

Use your CI secret store, scope the key to the live step, and restrict which jobs
receive it. This example assumes a trusted checkout and Python/Docker installed:

```yaml
- run: docker build -f containers/code/Dockerfile -t zenloop-code:demo .
- name: Live repository report
  env:
    ANTHROPIC_API_KEY: ${{ secrets.ANTHROPIC_API_KEY }}
    ZENLOOP_MODEL: ${{ vars.ZENLOOP_MODEL }}
    ZENLOOP_LIVE_TESTS: '1'
  run: >-
    python3 scripts/container_demo.py --image zenloop-code:demo
    --model "$ZENLOOP_MODEL" --output "$RUNNER_TEMP/repository-report"
```

Do not grant production credentials to untrusted pull-request workflows. Normal
Zenloop CI uses a synthetic key and scripted HTTP responses, not this paid step.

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
  python3 -m unittest discover -s scripts -p 'test_container_demo.py' -v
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

