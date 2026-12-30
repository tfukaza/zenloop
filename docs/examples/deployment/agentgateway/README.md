# Code containers with Agentgateway

Tier 3 keeps upstream credentials outside the agent process. Docker Compose runs
Code and the independent Agentgateway service; the Code broker is not involved. The SDK
continues to use its Anthropic adapter and native API proxy configuration.

```text
Code + example workload -- HTTPS / short-lived JWT --> Agentgateway
  writable copied workspace                           | Anthropic API key
  report artifacts                                    | scoped GitHub token
                                                      +-- HTTPS --> fixed APIs
```

The deployment exercises the Stock repository report, native token counting, and
a second report incorporating a typed `github_repository` tool. That tool reads
metadata for one operator-configured private repository; it accepts no URL or
repository argument. It is an example extension, not a new production CLI tool.

## Build and live use

Prerequisites: a local Linux Docker Engine or macOS Docker Desktop, Docker Compose,
Python 3.9+, OpenSSL, and an explicit Anthropic model. Remote Docker daemons and
Windows are not qualified. Build trusted sources before supplying credentials:

```sh
docker build -f code/Dockerfile -t zenloop-code:demo .
docker build -f docs/examples/deployment/workload/Dockerfile \
  -t zenloop-deployment-example:demo .
```

The runner uses the pinned Agentgateway image specified by the deployment bundle.
Make that image and the workload images available before running the demo.

```sh
docker pull cr.agentgateway.dev/agentgateway:v1.7.0@sha256:60216aafb03d37f94e952ff3d51d2f630a65b10ecaebdc0a864882f92610c45b
docker pull python:3.12-slim
```

The Python image runs readiness probes and the deterministic upstream fixture.
For the live demo, create restricted credential files outside the repository and
output directory using a trusted secret-delivery method. Do not put values into
shell arguments or enable shell tracing. Use a GitHub fine-grained token limited
to Metadata read for one designated private test repository.

```sh
ZENLOOP_LIVE_TESTS=1 python3 -m docs.examples.deployment.agentgateway.agentgateway_demo \
  --code-image zenloop-code:demo \
  --example-image zenloop-deployment-example:demo \
  --model "$ZENLOOP_MODEL" \
  --anthropic-key-file /private/anthropic-key \
  --github-token-file /private/github-token \
  --github-repository OWNER/PRIVATE_TEST_REPO \
  --output bin/deployment-agentgateway/run-001
```

Existing output directories are preserved. Paid inference requires the explicit
live gate. Reports use the existing six-model-call, 1,200-output-token budgets,
45-second model timeout, and default 180-second execution budget. Setup/startup
consume that budget before the workload sequence begins; startup and cleanup
also have separately bounded subprocess timeouts, so the budget is not a hard
wall-clock limit for the entire launcher.

## Credential ownership and policy

The trusted launcher creates temporary private staging outside report artifacts.
Agentgateway receives only the required upstream credential files, gateway TLS
key/certificate, public JWT verification keys, and trusted configuration. ZenLoop
receives the public CA certificate and a 15-minute gateway JWT. CA and JWT signing
keys remain outside workload access. No upstream provider environment variables,
host home/keychain, engine socket, or administration endpoint are exposed.

The JWT authorizes the entire workload, not individual agents in it. Generated
code can use that capability until expiry. It can spend model tokens and submit
content to permitted APIs. Hiding upstream credentials does not prevent these
authorized actions or establish universal protection against prompt injection.

Gateway authorization permits only native Anthropic Messages/counting POSTs and
the exact configured GitHub metadata GET. Other methods, routes, query strings,
and destinations are rejected. Backend credentials replace caller-supplied
credentials. The client rejects redirects and never falls back to direct keys.
Both HTTPS legs verify certificates and hostnames. Static credential and identity
changes require a new deployment; stopping the gateway revokes further access,
but cannot recall work already accepted upstream.

Code runs non-root with dropped capabilities, no privilege escalation, writable
workspace/artifact mounts, and no CPU/RAM cap. It joins only an internal workload
network. Agentgateway additionally joins the egress network. This is separate from
application routing: qualify actual host-service, IPv4/IPv6, DNS, and external
connectivity per platform rather than assuming `internal: true` is a complete
sandbox. Docker and host administrators remain trusted.

File-backed credentials are not an encrypted secret store. Agentgateway is part
of the trusted computing base and can read its upstream secrets. Its supported
authentication features do not establish an absolute security guarantee; review
the pinned release's advisories and keep administration inaccessible.

## Evidence and qualification

The runner records validation, reports, tool transcripts, native counting evidence,
image identities, host platform, elapsed time, and cleanup results without copying
private staging into output. When available, `resources.jsonl` records a gateway
CPU/RAM observation. Reports are published only after successful validation and
cleanup. Logs and upstream responses can contain sensitive application data;
inspect artifacts before sharing them. Synthetic sentinel checks cover exercised
paths, not universal redaction of arbitrary responses.

Deterministic tests use real Agentgateway and a fake HTTPS upstream with synthetic
secrets. They require no provider credentials or paid inference:

```sh
ZENLOOP_DOCKER_TESTS=1 python3 -m unittest docs.examples.deployment.agentgateway.test_agentgateway_demo -v
go test -race -tags zenloop_anthropic ./docs/examples/deployment/workload
```

The fixture is reachable only on the gateway side. Rejection cases check upstream
observations, not merely client status. Live-provider compatibility and model
quality are separate from scripted-model success. Qualification results and gaps
must be reported explicitly; no live result is implied by a deterministic pass.

Local qualification uses Docker Desktop Engine 29.5.2 and Compose 5.1.3 on macOS
with Linux arm64 images. The suite covers invalid gateway trust/hostname and
invalid upstream trust, credential separation, route/authentication rejection,
upstream errors/redirects/timeouts, gateway loss, and fixture-network isolation.
It does not independently qualify external IPv4/IPv6, DNS exfiltration, cloud
metadata, or every host-service path. Linux amd64 is configured in CI, not claimed
as locally verified. No live Anthropic or private-GitHub run has been performed.

Cleanup removes only the unique Compose project's resources and private staging
on normal/error/timeout/Ctrl-C paths. Forced termination or host failure can leave
resources behind. `run.json` records the project, private staging directory, and
Compose file path; `cleanup.json` records recovery information if teardown fails.
Substitute those recorded values in this command:

```sh
docker compose -p RECORDED_PROJECT -f RECORDED_COMPOSE_FILE \
  down --remove-orphans --volumes
```

After successful teardown, remove the recorded private staging directory, which
contains upstream credentials and signing keys. Never use a system-wide Docker
prune or remove another deployment's staging.

`run.json` records `project`, `compose_file`, and `private_staging`; on failure,
`cleanup.json` also records recovery information when available. Recover with
`docker compose -p PROJECT -f COMPOSE_FILE down --remove-orphans --volumes`, using
those exact recorded values, then remove only that recorded private staging
directory. It contains credentials: do not share or archive its contents. Successful
cleanup removes it automatically. Compose configuration is generated in that
private directory because it includes the delegated gateway JWT.

References: [Agentgateway release](https://github.com/agentgateway/agentgateway/releases/tag/v1.7.0),
[backend authentication](https://agentgateway.dev/docs/standalone/latest/documentation/configuration/security/backend-authn/key/),
[HTTP authorization](https://agentgateway.dev/docs/standalone/latest/documentation/configuration/security/http-authz/),
and [security policy/advisories](https://github.com/agentgateway/agentgateway/security).
