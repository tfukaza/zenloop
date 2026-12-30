# Code under OpenShell

The final [deployment demonstration](../../../.archive/deployment-demos.md) runs ZenLoop in an
OpenShell-managed Docker sandbox. OpenShell owns workload isolation, policy,
provider-secret storage, and credential substitution. Neither Agentgateway nor
the Code broker participates. The SDK continues to use its native Anthropic adapter.

```text
Trusted operator CLI -- authenticated TLS --> OpenShell gateway
                                                | provisions
                                                v
                                         ZenLoop sandbox
                                         writable workspace
                                         credential placeholders
                                                | mediated API requests
                                                v
                                         trusted supervisor
                                         policy + substitution
                                                | verified HTTPS
                                                v
                                         Anthropic / GitHub
```

The demo repeats the Stock repository report, native token counting, and a combined
report using the typed GitHub metadata tool shared with the Agentgateway example.
The GitHub operation reads one configured private repository with a fine-grained
token limited to Metadata read. It accepts no model-selected URL or repository.

For the three tool-execution tiers and the proposed worker-only OpenShell
placement, see [container deployment and tool isolation](../../../public/adk/04-guides/02-deploy-an-adk-tool-worker.md).
This recipe runs the whole application inside OpenShell; its qualification does
not cover the new worker-only topology or newer OpenShell releases.

## Prerequisites and gateway setup

Use Python **3.11+** (stdlib `tomllib`), **OpenSSL 3** for Ed25519 launch keys,
and OpenShell **v0.1.6** CLI, gateway, supervisor, and sandbox-runtime artifacts.
Verify release checksums and record image digests. Do not mix development builds
or floating `latest` artifacts with this recipe. The runner does not install
software, start a gateway, change your default gateway, or remove your gateway.

Prepare a dedicated authenticated gateway registered under a demo-specific name.
Use the bundle's gateway configuration template, selecting the Docker driver and
supervisor bridge networking. Supply operator TLS credentials outside workload
access. Never enable unauthenticated access, skip certificate verification, or
weaken kernel enforcement to make preflight pass. Protect the gateway database,
credential store, Docker socket, and operator configuration as trusted resources.

Follow the versioned [installation](https://docs.nvidia.com/openshell/v0.1.6/about/installation),
[gateway authentication](https://docs.nvidia.com/openshell/v0.1.6/how-it-works/gateways/authentication),
and [Docker runtime](https://docs.nvidia.com/openshell/v0.1.6/how-it-works/sandboxes/runtimes)
instructions. Docker Desktop on Apple Silicon and Docker Engine on Linux are
separate qualification targets. Kernel version alone is insufficient: Landlock,
seccomp, and runtime probes must pass. Windows, Podman, MicroVM, and Kubernetes
are not qualified by this recipe.

For a manually managed local gateway, create a short-lived demo PKI and private
state directory. These commands assume the verified v0.1.6 binaries are on PATH;
use the absolute downloaded paths instead when keeping binaries under `bin/`.
On macOS, the system LibreSSL does not support the Ed25519 generation command.
Install OpenSSL 3 and put its binary directory on PATH first, for example
`export PATH="/opt/homebrew/opt/openssl@3/bin:$PATH"` on Apple Silicon. Check
`openssl version` reports OpenSSL 3. Run from the repository root:

```sh
umask 077
ZENLOOP_OS_PRIVATE="$(mktemp -d /tmp/zenloop-openshell.XXXXXX)"
export ZENLOOP_OS_PRIVATE
openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
  -subj /CN=ZenLoop-OpenShell-Demo-CA \
  -keyout "$ZENLOOP_OS_PRIVATE/ca-key.pem" -out "$ZENLOOP_OS_PRIVATE/ca.pem"
openssl req -new -newkey rsa:2048 -nodes -subj /CN=zenloop-openshell-demo \
  -keyout "$ZENLOOP_OS_PRIVATE/gateway-key.pem" -out "$ZENLOOP_OS_PRIVATE/gateway.csr"
printf '%s\n' 'subjectAltName=DNS:localhost,DNS:host.docker.internal,IP:127.0.0.1' \
  'extendedKeyUsage=serverAuth' > "$ZENLOOP_OS_PRIVATE/server.ext"
openssl x509 -req -days 1 -in "$ZENLOOP_OS_PRIVATE/gateway.csr" \
  -CA "$ZENLOOP_OS_PRIVATE/ca.pem" -CAkey "$ZENLOOP_OS_PRIVATE/ca-key.pem" \
  -CAcreateserial -extfile "$ZENLOOP_OS_PRIVATE/server.ext" -out "$ZENLOOP_OS_PRIVATE/gateway.pem"
openssl req -new -newkey rsa:2048 -nodes -subj /CN=zenloop-demo-operator/OU=operator \
  -keyout "$ZENLOOP_OS_PRIVATE/client-key.pem" -out "$ZENLOOP_OS_PRIVATE/client.csr"
printf '%s\n' 'extendedKeyUsage=clientAuth' > "$ZENLOOP_OS_PRIVATE/client.ext"
openssl x509 -req -days 1 -in "$ZENLOOP_OS_PRIVATE/client.csr" \
  -CA "$ZENLOOP_OS_PRIVATE/ca.pem" -CAkey "$ZENLOOP_OS_PRIVATE/ca-key.pem" \
  -CAcreateserial -extfile "$ZENLOOP_OS_PRIVATE/client.ext" -out "$ZENLOOP_OS_PRIVATE/client.pem"
# Separate keys authenticate sandbox launches; do not reuse the TLS private key.
openssl genpkey -algorithm ED25519 \
  -out "$ZENLOOP_OS_PRIVATE/launch-signing.pem"
openssl pkey -in "$ZENLOOP_OS_PRIVATE/launch-signing.pem" -pubout \
  -out "$ZENLOOP_OS_PRIVATE/launch-public.pem"
openssl rand -hex 16 > "$ZENLOOP_OS_PRIVATE/launch-kid"
python3 - <<'PYCONFIG'
import os
from pathlib import Path
private = Path(os.environ['ZENLOOP_OS_PRIVATE'])
source = Path('docs/examples/deployment/openshell/gateway.example.toml').read_text()
(private / 'gateway.toml').write_text(source.replace('/ABSOLUTE/PRIVATE', str(private)))
PYCONFIG
```

Review the generated TOML, replace the trusted-runtime image tags with the pinned
v0.1.6 digests, and pull those images before startup. The template's supervisor
callback uses Docker Desktop's `host.docker.internal`; on Linux set it to the
bridge-reachable host address and include that address in the gateway certificate
SAN before signing. Do not use a hostname/certificate verification bypass.

```sh
openshell-gateway config preflight --path "$ZENLOOP_OS_PRIVATE/gateway.toml"
XDG_STATE_HOME="$ZENLOOP_OS_PRIVATE/state" \
  openshell-gateway --config "$ZENLOOP_OS_PRIVATE/gateway.toml" \
  > "$ZENLOOP_OS_PRIVATE/gateway.log" 2>&1 &
ZENLOOP_OS_GATEWAY_PID=$!
ZENLOOP_OS_CLIENT_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/openshell/gateways/zenloop-openshell-demo/mtls"
# Use a fresh gateway registration; do not overwrite an existing operator bundle.
test ! -e "$ZENLOOP_OS_CLIENT_DIR" || { echo "Gateway bundle already exists" >&2; exit 1; }
mkdir -p "$ZENLOOP_OS_CLIENT_DIR"
cp "$ZENLOOP_OS_PRIVATE/ca.pem" "$ZENLOOP_OS_CLIENT_DIR/ca.crt"
cp "$ZENLOOP_OS_PRIVATE/client.pem" "$ZENLOOP_OS_CLIENT_DIR/tls.crt"
cp "$ZENLOOP_OS_PRIVATE/client-key.pem" "$ZENLOOP_OS_CLIENT_DIR/tls.key"
openshell gateway add https://127.0.0.1:17670 --local --name zenloop-openshell-demo
openshell --gateway zenloop-openshell-demo status -o json
openshell --gateway zenloop-openshell-demo gateway info -o json
```

Pass the actual operator-owned TOML used to start this gateway to `--gateway-config`.
The runner checks the declared TLS/mTLS and Docker-bridge settings and records its
SHA-256. The operator is responsible for confirming that file and its effective
environment overrides describe the running instance; a local file is not remote
attestation. Retain the generated configuration with mTLS enforcement enabled.
A successful HTTPS status alone does not independently prove the server requires
client authentication. Verify an unauthenticated request to a protected gateway
operation is rejected. Keep the gateway log private. After all demo resources are
removed, stop only the recorded gateway process, remove its dedicated CLI
registration, and remove its private state/client bundle. Do not delete another
installation's database or certificates.

Build the trusted workload images before supplying credentials:

```sh
docker build -f code/Dockerfile -t zenloop-code:demo .
docker build -f docs/examples/deployment/workload/Dockerfile \
  -t zenloop-deployment-example:demo .
```

## Run the live demonstration

Store operator-supplied keys in restricted files outside the checkout and output
directory. The runner supplies values only to the trusted provider-creation CLI
subprocess environment; arguments contain variable names, not values. Avoid shell
tracing. These local files remain your responsibility after the demo.

```sh
ZENLOOP_LIVE_TESTS=1 python3 -m docs.examples.deployment.openshell.openshell_demo \
  --gateway zenloop-openshell-demo \
  --gateway-config "$ZENLOOP_OS_PRIVATE/gateway.toml" \
  --code-image zenloop-code:demo \
  --example-image zenloop-deployment-example:demo \
  --model "$ZENLOOP_MODEL" \
  --anthropic-key-file /private/anthropic-key \
  --github-token-file /private/github-token \
  --github-repository OWNER/PRIVATE_TEST_REPO \
  --output bin/deployment-openshell/run-001
```

Each run imports uniquely named local provider profiles, creates provider
instances, and attaches them to owned sandboxes. Profiles name the exact workload
executables and permit only Messages/counting POSTs and the configured GitHub
metadata GET. No policy proposals are approved automatically. Other destinations,
methods, paths, or executables remain denied.

The runner uploads prepared fixture and configuration files individually through
OpenShell's file-transfer API; prompts enter the exec stream. Transcripts temporarily
use the reserved `/workspace/.zenloop-artifacts` directory because OpenShell file
transfer is scoped to the workspace. The runner downloads those transcripts and
removes only that reserved directory before downloading and validating both actual
workspaces. Unexpected additions or changes elsewhere still fail fixture checks. It does not use
host bind-mount exceptions. Existing output directories are preserved. Workspace,
artifacts, and required temporary paths are writable; system executables and
OpenShell runtime files remain protected. No ZenLoop CPU/RAM caps are added;
record effective platform limits rather than assuming runtime defaults are absent.

## Why the configuration uses environment credentials

Unlike Agentgateway, this recipe calls native API URLs, with no ZenLoop gateway
configuration. Within the sandbox, OpenShell provides an opaque placeholder:

```yaml
session:
  clients:
    anthropic:
      provider: anthropic
      connection:
        credential: {source: env, variable: ANTHROPIC_API_KEY}
defaults:
  model: {client: anthropic, id: claude-haiku-4-5}
  tools: [read, glob, search]
```

The actual model is selected explicitly by the runner. OpenShell's supervisor
resolves the placeholder only at an endpoint authorized by the attached provider
profile and policy. A shell or file tool may see a placeholder, but must not see
the upstream key. Any code with the permitted workload authority can still invoke
the permitted API and submit workspace content; this is not a guarantee against
all prompt injection, data disclosure, or model spending.

OpenShell performs TLS inspection and supplies workload trust configuration.
Retain verified TLS on both legs. Do not replace its trust bundle or configure
opaque `tls: skip` tunnels. See [native inference](https://docs.nvidia.com/openshell/v0.1.6/how-it-works/inference)
and [provider bindings](https://docs.nvidia.com/openshell/v0.1.6/how-it-works/providers/overview).

## Evidence, failure handling, and cleanup

Keep the existing six-call/1,200-output-token per-report budgets and 45-second
model timeout. Startup, execution, transfers, and cleanup have bounded waits.
The runner saves reports only after validation and successful cleanup. Artifacts
include transcript/tool evidence, count output, sanitized component/resource
metadata, validation, and owned-resource recovery information. Never export raw
provider records, credential-store contents, or private control-plane material.

Cleanup deletes only resources created by that run: sandboxes, provider instances,
profiles, and private staging. It leaves the dedicated operator gateway intact.
On partial cleanup failure, retain recovery evidence and report failure. Forced
termination can leave resources behind: inspect the recorded exact resource names
and delete only those through the named gateway. Removing a provider instance
does not revoke its original upstream API key.

## Qualification

For a disposable synthetic qualification environment, use Python 3.11+, OpenSSL
3, the two built workload images, and checksum-verified OpenShell v0.1.6 CLI and
gateway binaries:

```sh
python3 -m docs.examples.deployment.openshell.qualify_openshell \
  --openshell /absolute/path/to/openshell \
  --gateway-binary /absolute/path/to/openshell-gateway \
  --openssl /absolute/path/to/openssl3
```

The helper uses isolated XDG state, an authenticated temporary gateway, synthetic
credentials, and two fake HTTPS services. It does not change your default gateway.
The pinned Docker driver exposes custom CA trust through its corporate-proxy
settings, so the helper uses a test-only CONNECT forwarder restricted to those
two fixture ports. The forwarder transports encrypted bytes and performs no
credential injection. OpenShell still verifies TLS and substitutes credentials.
The live deployment above needs no such forwarder. Cleanup failures return
nonzero and preserve the private synthetic state with a recovery path.

Ordinary tests require no OpenShell, real credentials, or paid APIs. Opted-in
integration tests require a prepared authenticated Docker gateway and fixture CA
trust, and fail when those prerequisites or kernel checks are missing. They must
use real OpenShell mediation and independently observed fake HTTPS upstreams;
a mocked CLI does not qualify runtime security.

Two opt-in runtime scenarios are implemented: native reports/counting/GitHub with
artifact sentinel checks, and positive-control-backed filesystem, executable,
endpoint, direct-socket, runtime-socket, and provider-detachment probes. Ordinary
runner tests cover live gating, output ownership, interruption, cleanup, and
configuration rejection. The complete 10-test suite passed locally through the
disposable qualifier on macOS with Docker Desktop Engine 29.5.2, Compose 5.1.3,
and Linux arm64 images. Both native reports, counting, GitHub metadata, and the
policy-boundary scenario ran through real OpenShell. Linux amd64 is configured in
CI and is not claimed as locally verified. No paid-provider run was performed.

Invalid upstream/gateway TLS, service outages, broader external IPv4/IPv6, cloud
metadata, and comprehensive host-service isolation are not yet qualified by this
recipe. Never use real metadata endpoints for probes. A mocked CLI does not
establish enforcement or placeholder secrecy.

Record actual platform results and unsupported cases separately. Live Anthropic
and private-GitHub compatibility is independent of scripted-model success. No
production-security or cross-platform guarantee follows from one passing run.
