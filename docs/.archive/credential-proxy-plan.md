> Historical deployment plan. The client/authentication API is superseded by
> [named provider clients](provider-client-model-api-plan.md) and
> [current authentication](../public/adk/03-reference/02-models/02-provider-authentication.md). Security deployment work
> remains separate.

# Credential proxy and isolated deployment plan

Status: client-side native LLM proxy support implemented. Whole-agent isolation,
secure cross-boundary Code broker communication, managed gateway deployment, and
external-platform qualification remain future work.

Deployment roadmap: [five demonstrations](deployment-demos.md), starting with
the [local keychain demo](../public/code/04-guides/04-deployment/01-local-keychain-demo.md). The Code broker is messaging and coordination
only: do not implement credential storage, injection, or request proxying in the Code broker.
The tier 3 prototype uses standalone Agentgateway; see [the deployment guide](../examples/deployment/agentgateway/README.md). External FOSS gateways own those responsibilities; Compose initially assembles
the services.

## Implemented client connection contract

ZenLoop supports direct keychain/environment credentials or a root `proxy` section
in `.zenloop/config.yaml`. The proxy configuration contains provider-native route
roots and explicit bearer authentication from environment/keychain, or `none` for
literal-loopback development endpoints. Direct `credentials` and `proxy` sections
are mutually exclusive. Canonical provider identifiers are `openai`, `anthropic`,
`google`, and `inception`.

All harness-managed root, child, compaction, and supported counting requests use
the selected proxy routes. Missing routes, authentication failures, redirects, and
proxy outages fail without direct-provider fallback. Provider keys are never
resolved in proxy mode. Native request formats, reasoning replay, and protocol
headers remain adapter-owned. The gateway owns upstream authentication.

Provider clients own typed connection configuration; agents and harness sessions
hold named immutable client sets. Environment credentials are the default without
keychain fallback. Go callbacks support dynamic keys and custom request
authentication; command helpers remain unsupported. Gateway-mode harness sessions
require registry-bound models and compiled helpers. Credential values can rotate
between requests; routing changes require a new harness session. See
[current credential configuration](../public/code/03-reference/02-project/03-provider-credentials.md) for the API and YAML.

## Future deployment direction

Cover general HTTP APIs, including email and GitHub, as well as LLM inference.
Keep the SDK independent of gateway vendors and container runtimes. Deployment
recipes package independent FOSS components, or let OpenShell supply
isolation and credential handling. The Code broker owns messaging and
coordination. Its current same-user Unix-socket assumptions are unsuitable for
untrusted container clients; authenticated transport is separate future work.

The existing Docker command backend isolates individual executions; ZenLoop and
exposed Go tools remain on the host. Whole-agent containers need a separate
launcher/deployment contract. The implemented client routing is not OS egress
control and does not isolate arbitrary custom tools or transports.

## Architecture

### Independent gateway deployment with optional Code broker messaging

```text
Agent container / VM
  ZenLoop + shell + dependencies
         |
         | authorized HTTP requests
         v
Trusted deployment outside agent control
  General credential proxy --------> configured upstream APIs
  Optional LLM gateway ------------> model providers
         |
         +---- credential backends: keychain / external secret manager

  Code broker messaging <------------> authenticated sandbox clients
  Launcher/runtime control --------> creates and restricts agent workloads
```

Bundle the selected gateway as a separately versioned process or container.
Keep its lifecycle, configuration, credentials, and administration on the trusted
side. The messaging store must not become a provider-secret database. An existing
secret manager may supply gateway credentials using a supported backend or
trusted helper; its identity must remain outside the sandbox.

Evaluate a general HTTP proxy/authentication engine alongside LLM gateway
features. A product that only implements model APIs does not satisfy the general
HTTP requirement by itself. Avoid proxy chains unless a measured feature gap
requires separate components.

### OpenShell or externally managed deployment

The external platform owns sandbox launch, egress enforcement, and credential
injection. ZenLoop consumes its endpoint/authentication/transport configuration;
The Code broker provides messaging through the same restricted client interface. Do not
start a competing credential gateway or nest our command containers by default.

The [OpenShell deployment recipe](../examples/deployment/openshell/README.md) implements the versioned Docker prototype. Its documented
v0.1.6 model uses provider attachments, native upstream APIs, and injected
placeholders. Qualify the exact version instead of depending on changing CLI or
proxy internals.

### Initial HTTP behavior and trust boundary

Proposed default: explicit reverse-proxy service endpoints for our managed
deployment. Existing SDKs can use a configured base URL. External interception
proxies, including OpenShell, remain supported through deployment configuration.
Transparent HTTPS interception and arbitrary protocol tunneling are not required
for the first managed implementation.

- Trusted service configuration identifies an upstream HTTPS origin, credential
  reference, authentication header/scheme, permitted methods/routes, and allowed
  workloads. Missing or invalid authorization fails closed.
- Start with bearer tokens, Basic authentication, and configured API-key headers.
  The proxy consumes its own client authentication, overwrites configured upstream
  auth headers, and keeps request/response bodies compatible with native clients.
- The authenticated workload selects only services it is allowed to use. Agent
  supplied URLs, forwarding headers, redirects, DNS changes, or route traversal
  must not redirect credentials to an unapproved destination. Block credential
  use against management, metadata, token-export, and request-echo endpoints.
- A trusted launcher establishes workload identity. Names in prompts, tool
  arguments, or request bodies do not establish identity. Agents sharing one
  process or sandbox share its authority unless a separate boundary is added.
- Credential confidentiality does not restrict all authorized actions or data.
  Use upstream account scopes and proxy route controls first. Richer application
  policy is optional follow-up work, not implied by keeping a key hidden.
- Credential stores, helper code/configuration, gateway binaries, management
  endpoints, host process access, and runtime sockets must remain inaccessible
  and unmodifiable by sandbox code. Trusted components must not execute code from
  the agent workspace while possessing credentials.
- Restrict network access through runtime enforcement. Client proxy settings
  alone are not enforcement. Additional build/download egress needs explicit
  policy and must not grant credentials or access to trusted administration.
- Never log credentials, full auth headers, or secret-manager output. Treat
  gateway tokens/placeholders as sensitive capabilities. Native upstream
  responses can contain sensitive data; do not claim universal secret detection
  or rely on response redaction to make arbitrary endpoints safe.

Non-HTTP protocols, signing schemes, browser logins, and applications that must
receive raw secrets require separate evaluation. Do not claim universal support.
Passing a secret into agent-controlled application code forfeits the
non-disclosure property for that secret.

## Implementation sequence

### 1. Evaluate and select components

- Compare FOSS candidates for generic credential injection, client authorization,
  native API forwarding, rotation/revocation, configuration, secret-backend
  integration, operational dependencies, and redistribution requirements.
- Candidates include Envoy for general HTTP injection, and Agentgateway, Bifrost,
  or LiteLLM for inference features. These are evaluation candidates, not a
  commitment to bundle all of them or a claim that each meets every requirement.
- Exercise the exact protocols ZenLoop uses: OpenAI Responses and token counting,
  Anthropic Messages/counting and beta headers, Gemini Interactions, and Mercury.
  Preserve native request fields and opaque reasoning/replay data.
- Include a fake email-style HTTP API using the same generic configuration path.
  Record feature gaps, runtime overhead, and OSS/enterprise boundaries. Select
  the smallest component set that passes the required behavior.

### 2. Qualify implemented connection wiring

- Qualify the implemented native-route connection contract against selected
  gateways. Keep gateway/runtime libraries out of the core SDK.
- Expose explicit gateway authentication and TLS configuration at the harness or
  launcher boundary. Support scoped gateway tokens and injected placeholders.
  Do not reintroduce automatic provider-key discovery or keychain fallback in
  explicitly selected proxy mode.
- General HTTP applications keep their existing clients and receive service
  URLs/authentication capabilities from deployment configuration. A ZenLoop tool
  adapter is not required merely to authenticate an HTTP API request.

### 3. Package the trusted gateway and whole-agent workload

- Supply pinned artifacts, configuration examples, readiness checks, and bounded
  startup/shutdown and failure handling. Support an externally supplied gateway.
- Implement the first qualified container runtime, with explicit whole-agent
  launch, a dedicated secret-free workspace, resource limits, restricted mounts,
  and enforced network policy. Keep runtime control sockets outside workloads.
- Document the selected runtime's shared-kernel or VM boundary. Qualify Docker,
  Podman, and VM backends independently; executable-name substitution is not a
  compatibility test.
- Keep lifecycle control in the external deployment recipe. Docker Compose owns
  startup and cleanup for the demonstrations; the Code broker owns messaging only.

### 4. Secure cross-boundary messaging

- Add authenticated transport for sandbox clients without exposing the current
  trusted-host socket or Valkey. Bind client registration to launcher-issued
  identity and restrict access to the assigned agents and channels.
- Separate administration from agent messaging. Preserve existing delivery,
  notification, recovery, lease, and cancellation behavior across the transport.
- Make messaging optional so proxy-backed ZenLoop can run without the Code broker.

### 5. Qualify alternate deployments and migrate documentation

- Run the same client/security scenarios with OpenShell and with an externally
  operated gateway. Version-pin recipes and record platform-specific limitations.
- Document local keychain, managed proxy, and external-platform setup, including
  secret-manager integration on the trusted gateway side.
- Publish only guarantees verified for the selected deployment. No silent
  fallback to real provider keys, unrestricted host execution, or direct egress
  when proxy/runtime startup or authorization fails.

## Acceptance and validation

Ordinary tests use fake upstreams, fake secret backends, and sentinel credentials;
they require neither personal secrets nor paid APIs. Runtime/OpenShell tests are
explicit integration suites against qualified versions.

- Native inference, supported token-count calls, general HTTP API requests, and
  conversation replay work through the selected gateway.
- Only the upstream fixture observes the real sentinel credential. Sandbox
  environment, files, argv, accessible process memory, transcripts, and client
  diagnostics contain only delegated auth material or placeholders.
- Wrong workload/service, expired/revoked access, route traversal, hostile
  redirects, forged forwarding headers, unauthorized destinations, and direct
  access to credential stores, metadata, administration, or engine sockets fail.
- Test configured provider rotation and access revocation, including requests
  already in flight. Document activation timing and what cannot be recalled;
  never promise cancellation of an operation already accepted by the upstream.
- Exercise upstream failures, secret-backend outages, TLS failures, gateway loss,
  container failure, cancellation, restart, and incomplete-cleanup reporting.
- Sandbox messaging cannot impersonate another workload, self-grant channel
  access, or invoke trusted-host administration; existing durability behavior is
  retained.
- Measure startup time, idle resources, request overhead, and concurrency under
  representative workloads. Set budgets after the prototype establishes a
  baseline; do not invent latency or cost guarantees.

## Decisions to resolve before implementation

1. **Packaging:** use a deployment bundle with independently managed services.
   Docker Compose starts the first prototype; the Code broker does not supervise gateways
   or provision workloads in the deployment demos.
2. **Gateway:** choose one qualified FOSS implementation or the minimum necessary
   pair after the native API and general HTTP evaluation.
3. **Runtime:** choose Docker or Podman for the first managed deployment and pin
   its supported host platforms. VM isolation remains an independent option.
4. **Identity:** choose initial workload authentication, issuance, expiry, and
   revocation mechanisms supported by the selected gateway. Keep tokens scoped to
   service use and administrative credentials outside workloads.
5. **First service policies:** define the initial native LLM routes and one
   general HTTP service; decide whether cost/rate enforcement is required for
   v1 or remains gateway-specific. Fine-grained application policies are deferred.

## References

- [Existing credential behavior](../public/code/03-reference/02-project/03-provider-credentials.md)
- [Existing command isolation](../public/code/03-reference/03-tools/03-command-sandboxing.md)
- [Code broker guide](../public/code/04-guides/03-message-broker/01-run-the-message-broker.md)
- [Envoy HTTP credential injection](https://www.envoyproxy.io/docs/envoy/latest/configuration/http/http_filters/credential_injector_filter)
- [OpenShell v0.1.6 provider bindings and injection](https://docs.nvidia.com/openshell/v0.1.6/how-it-works/providers/overview)
- [OpenShell v0.1.6 native inference](https://docs.nvidia.com/openshell/v0.1.6/how-it-works/inference)
- [Docker Sandboxes credential handling](https://docs.docker.com/ai/sandboxes/configuration/credentials)
