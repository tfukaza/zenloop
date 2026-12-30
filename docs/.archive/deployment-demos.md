# Deployment demonstrations

Build these use cases one at a time. Each combines an architecture explanation,
a runnable demo, deterministic end-to-end tests, and a record of actual results.
Use the same small [Stock repository](../examples/deployment/repository) throughout.
Live model runs initially use an explicitly selected Anthropic model.

**The Code broker owns messaging and coordination only.** It will not store upstream
credentials, inject credentials, or implement an LLM/general HTTP proxy. Use
independent FOSS components such as Agentgateway or OpenShell for those responsibilities.
The core SDK stays independent of deployment components.

## Phases

| Phase | Deployment | Status and purpose |
|---|---|---|
| 1 | Code on the host; keychain | [Runnable local demo](../public/code/04-guides/04-deployment/01-local-keychain-demo.md); qualify credential loading and report evidence |
| 2 | One Code container; environment credentials | [Runnable container demo](../public/code/04-guides/04-deployment/02-container-deployment.md): CI-style execution, limited tools, writable repository, collected artifacts |
| 3 | Code container + Agentgateway | [Agentgateway demo](../examples/deployment/agentgateway/README.md): independent runtime and credential proxy, without the Code broker |
| 4 | Two Code containers + the Code broker + Agentgateway | [Code broker orchestration guide](../public/code/04-guides/03-message-broker/03-cross-process-messaging-demo.md): mTLS messaging, idle wakeup, and a combined report; the Code broker runs in a container too |
| 5 | Code under OpenShell | [OpenShell guide](../examples/deployment/openshell/README.md): externally managed sandboxing, credential substitution, and network policy |

Phase 2 injects credentials at runtime, never at image build time. The workload
receives the provider key. Explain environment delivery versus mounted secrets
without claiming either hides a secret from authorized application code.

Phase 3 starts with Docker Compose. Qualify Agentgateway's native forwarding and
credential injection before choosing a pinned deployment version. Include native
inference and supported token-count routes, plus a read-only GitHub operation
whose token stays at the gateway. Select the exact GitHub endpoint and permissions
when detailing this phase. Authenticate workloads separately from upstream APIs;
test that proxy failures cannot cause direct-provider fallback. Check network
enforcement separately from application routing.

Phase 4 splits repository analysis between two workloads and exchanges findings
through the Code broker. Add authenticated network transport and workload authorization;
preserve delivery/recovery semantics. Keep broker administration and Valkey
unreachable from agent workloads. Compose owns deployment lifecycle; this phase
does not add container-management APIs to the Code broker.

Phase 5 repeats repository and GitHub demonstrations under a qualified, pinned
OpenShell release. Its placeholder substitution and native-endpoint routing need
independent testing; do not assume the Agentgateway configuration transfers unchanged.
Code broker communication can reuse phase 4's authenticated transport.

Podman and Kubernetes are later qualifications, not implied by Docker support.
A2A, service meshes, cloud identity federation, and secret-manager integrations
are learning topics/future work, not prerequisites for these demos.

## Per-phase workflow

1. Discuss the architecture, libraries, boundaries, and tradeoffs before coding.
2. Finalize concrete tests and independently review their assertions/fixtures.
3. Implement the smallest deployment and document exact commands and cleanup.
4. Run deterministic tests and separately enabled live demonstrations.
5. Independently review code, resolve findings, and record verified limitations.

Each guide explains prerequisites, versions, credential locations, request flow,
setup/run/inspection commands, failure diagnosis, and cleanup. Artifacts include
the report, tool evidence, configuration metadata without secret values, timings,
and explicit pass/fail/skip results. Do not equate a scripted model passing with
real model quality or live-provider compatibility. Measure resource use when
qualifying each deployment without arbitrary performance pass/fail thresholds.

## Backend concepts to learn alongside the demos

- Container runtimes execute workloads. Compose assembles a local deployment;
  Kubernetes orchestrates workloads and Services across a cluster.
- Service discovery gives workloads stable names rather than fixed container IPs.
- HTTP handles requests/responses; the Code broker handles asynchronous agent messages.
- Gateway authentication identifies the calling workload. Upstream credentials
  authorize the gateway's request to an external API; these are separate secrets.
- A credential proxy is not automatically a secret manager. Initially use the
  gateway's supported secret inputs, then evaluate external secret stores or
  workload identity where needed.

Primary references: [Compose networking](https://docs.docker.com/compose/how-tos/networking/),
[Compose secrets](https://docs.docker.com/compose/how-tos/use-secrets/),
[Kubernetes Services](https://kubernetes.io/docs/concepts/services-networking/service/),
[service accounts](https://kubernetes.io/docs/concepts/security/service-accounts/),
[Agentgateway backend authentication](https://agentgateway.dev/docs/standalone/latest/documentation/configuration/security/backend-authn/),
and [OpenShell providers](https://docs.nvidia.com/openshell/v0.1.6/how-it-works/providers/overview).
