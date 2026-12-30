---
slug: deployment-broker
label: Cross-process messaging demo
---

# Messaging across ZenLoop Code processes

Docker Compose runs two Code workers and a shared ZenLoop Code message broker.
Each worker hosts one agent with its own session, conversation, workspace, and certificate. Broker
coordinates messages; Compose starts and stops containers. Broker does not launch
containers, store model credentials, or proxy inference.

```text
lead worker   -- mTLS --> Broker -- Unix socket --> private Valkey
review worker -- mTLS -->   |
                            +-- durable inboxes and channels
both workers  -- HTTPS --> Agentgateway -- HTTPS --> Anthropic
```

Use this after the [Agentgateway guide](../../../../examples/deployment/agentgateway/README.md). The deployment
uses existing SDK messaging tools and idle-agent scheduling. It adds standard Go
TLS transport to Broker; no service mesh, A2A, or additional networking library is
required. Kubernetes can eventually deploy the same components, but Kubernetes
networking alone does not authenticate or encrypt application traffic.

## Build and run without credentials

Prerequisites: Go 1.26+, Python 3.9+, OpenSSL, a nonroot host account, Docker Engine
or Docker Desktop, and Docker Compose. Run from the repository
root:

```sh
docker build -f code/broker/Dockerfile -t zlc-broker:demo .
docker build -f docs/examples/deployment/cross_process_messaging/team/Dockerfile -t zenloop-team:demo .
python3 -m docs.examples.deployment.cross_process_messaging.broker_demo --fixture \
  --output bin/deployment-broker/my-fixture-run
```

Broker's image builds Valkey 9.1.3 from a checksum-verified source archive. The
launcher uses a unique Compose project and private temporary signing material.
Images must already exist locally; runtime image pulls are disabled.

The deterministic mode runs real Code-loaded SDK sessions, Code read tools,
Broker, Valkey, certificate verification, notification streams, and model-facing
publication tools. Scripted SDK models check actual tool feedback and delivered
input. It starts neither Agentgateway nor external inference: **this mode qualifies
messaging and orchestration, not native provider adapter or model quality**. The
separate Agentgateway suite covers its forwarding paths.

The review worker creates and joins the team channel, then waits for a message.
After its readiness artifact exists, the launcher starts the lead worker, which
joins the channel.
The lead reads README.md and publishes a review request. Broker delivers it and
wakes the worker, which reads stock.go and stock_test.go and publishes findings.
The lead receives those findings and produces a combined report. The launcher
passes only startup readiness; task messages and findings travel through Broker,
not shared files. Workloads cannot mount each other's workspace or artifacts.

## Live model demonstration

Use an explicit Anthropic model and a credential file outside the repository and
artifact directory. Build/pull the pinned Agentgateway image and `python:3.12-slim` readiness image
from its guide. The launcher validates gateway configuration and probes HTTPS
readiness with certificate verification before launching workloads.

```sh
ZENLOOP_LIVE_TESTS=1 python3 -m docs.examples.deployment.cross_process_messaging.broker_demo \
  --model "$ZENLOOP_MODEL" \
  --anthropic-key-file /private/anthropic-key \
  --output bin/deployment-broker/my-live-run
```

Agentgateway receives the Anthropic key; workloads receive a short-lived gateway
JWT. This recipe permits only native Anthropic Messages and counting routes,
without a GitHub credential. Each agent has its own copied `.zenloop/config.yaml`.
The launcher configures the existing native Anthropic adapter through the proxy;
Broker never sees those requests or credentials. Live model compliance and output
are not guaranteed by scripted success. No live-provider qualification is implied.

## SDK integration and identity

A calling application constructs one broker client per worker and supplies it to
Code or directly to an SDK session:

```go
certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
if err != nil { return err }
// roots is an x509.CertPool populated from the trusted Broker CA.
broker, err := brokerclient.New(ctx, brokerclient.Config{
    Endpoint: "https://broker:8443", Namespace: "deployment-demo",
    TLSConfig: &tls.Config{
        RootCAs: roots, Certificates: []tls.Certificate{certificate},
        MinVersion: tls.VersionTLS13,
    },
})
if err != nil { return err }
// The host owns broker.Close; closing one session does not stop Broker.
cfg, err := codeyaml.LoadSession(ctx, codeyaml.SessionConfig{
    WorkingDir: "/workspace", Messaging: broker,
})
if err != nil { return err }
cfg.Root.Tools = append(cfg.Root.Tools, messagingtools.Publish{})
session, err := sdk.NewSession(ctx, cfg.Root, cfg.Config)
```

Use `SocketPath` for local Unix connections or `Endpoint` plus `TLSConfig` for
HTTPS; the modes are mutually exclusive. The network client ignores ambient HTTP
proxies, rejects redirects, and never falls back to plaintext. Server hostname and
certificate-chain verification remain enabled. Go's standard library performs
TLS; ZenLoop implements the application identity binding and authorization checks.

Broker requires TLS 1.3 and verified client certificates. The demo's allowlist is:

- `spiffe://zenloop.demo/workload/lead`
- `spiffe://zenloop.demo/workload/worker`

These are manually issued certificate URI SAN identities, not deployment of a
SPIFFE identity service. Each client registration is durably bound to its verified
identity. Another allowed workload cannot reuse that registration's credentials
for operations, heartbeats, or notification streams. Individual agents retain
Broker-issued readable IDs and their own inboxes, independent of certificate names.

Remote clients can message and administer channels under ordinary agent ownership
rules. Trusted-host channel listing and deletion are denied over the network.
This is one collaborating team and one Broker namespace, not hostile multi-tenant
isolation. Code executed inside a workload can exercise that workload's granted
identity; mTLS does not distinguish the host application from its child commands.

## Ownership, evidence, and recovery

Only Broker mounts its persistent state. Valkey listens on a private Unix socket
and has no network port. Broker joins only the internal messaging network; it has
no inference credential, administration port, or public host port. In live mode,
Agentgateway has a separate model network and external egress. Workloads run
nonroot with dropped capabilities and no privilege escalation, without CPU/RAM
caps. Docker and host administrators remain trusted.

Certificates and keys are mounted individually and read-only. Workloads receive
only their own private key and the public CA; signing keys stay on the launcher
host. Compose file-backed secrets/mounts are not an encrypted secret store.
The launcher issues one-day demo certificates; renewal and revocation are not
implemented. New connections verify expiry; active TLS connections are not
continuously revalidated. Restart the deployment to change credentials or trust.

Each output contains readiness identities, complete transcripts, tool receipts,
model results, a combined report, image identities, validation, and CPU/RAM samples
when available. Validation checks unchanged fixture files, complete actual read
results, both publication receipts, sender identities and delivered bodies, fixed
inventory calculations, and clean workload exit. Admission receipts mean accepted
by Broker, not processed by the recipient. Reports are published only after
validation and cleanup. Artifacts may contain application data; inspect before
sharing. Resource observations impose no performance thresholds.

Broker restart with the same state preserves messaging within existing lease and
recovery budgets (defaults 60 and 30 seconds respectively). Failed saves retain
messages. Restoring a crashed ZenLoop conversation is unsupported; expiring a
client fences its registrations. See [messaging semantics](../../../adk/03-reference/03-runtime/10-message-delivery.md).

Normal completion, errors, timeout, and Ctrl-C tear down only the owned Compose
project and its private staging. Forced termination can leave resources behind.
`run.json` records the project, Compose file, and private staging path. If cleanup
fails, `cleanup.json` retains recovery information; execute:

```sh
docker compose -p RECORDED_PROJECT -f RECORDED_COMPOSE_FILE \
  down --remove-orphans --volumes
```

After successful teardown, remove only that recorded private staging directory.
A failed run must not be interpreted as a successful report.

## Qualification

```sh
python3 -m unittest docs.examples.deployment.cross_process_messaging.test_broker_demo -v
ZENLOOP_DOCKER_TESTS=1 python3 -m unittest docs.examples.deployment.cross_process_messaging.test_broker_demo -v
go test -race ./code/brokerclient
go -C code/broker test -race ./...
```

Broker's real-server Go tests additionally need
`ZENLOOP_TEST_VALKEY_BINARY=/absolute/path/to/valkey-server`. They cover rejected
certificates, foreign registration credentials, service restart, and denied
network administration. Ordinary tests require no provider keys.

Local qualification: all ten Python tests passed using real Docker Compose on
macOS arm64 with Linux arm64 images, including the complete deterministic
exchange. A retained historical example is `bin/deployment-garden/qualification-5`; it completed
in 3.744 seconds including setup/cleanup. Go transport/security qualification is
recorded separately by its test results. No paid calls were made.

Qualification is platform-specific. No Kubernetes/Podman, broad external network
isolation, automated certificate rotation, or paid live-provider result is claimed.

References: [Go TLS](https://pkg.go.dev/crypto/tls),
[Compose service discovery](https://docs.docker.com/compose/how-tos/networking/),
[Compose secret delivery](https://docs.docker.com/compose/how-tos/use-secrets/),
[Kubernetes NetworkPolicies](https://kubernetes.io/docs/concepts/services-networking/network-policies/).
