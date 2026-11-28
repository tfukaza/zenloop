# Named provider clients and typed model configuration

Status: implemented and validated, November 14, 2026. Supersedes the alternatives in the
[discussion draft](../sdk/provider-client-model-api-draft.md).

## Goal and boundaries

Configure authentication and transport once on reusable provider clients. Give
agents a named collection of available clients, and select models through
`Clients().SelectModel(name, typedConfig)`. Model settings remain provider-specific Go
structures. Switching models does not require capturing original client objects.

This change includes SDK APIs, coding-harness Go/YAML configuration, consumers,
tests, and documentation. It does not implement sandbox services, transparent
interception, browser login, secret-manager integrations, or a new security model.
Client registration is routing configuration, not an OS security boundary.

## Provider clients and selection

Split each adapter's existing configuration into `ClientConfig` and `ModelConfig`.
Implement the same design for OpenAI, Anthropic, Google, and Inception.

- `ClientConfig` owns `BaseURL`, `HTTPClient`, and
  `Connection provider.ConnectionConfig`.
- `ModelConfig` owns `Model`, input-context metadata overrides, output limits,
  provider-specific reasoning controls, and the existing typed `Options`.
- `NewClient(ClientConfig)` validates and snapshots configuration without reading
  credentials, invoking callbacks, or making network requests.
- Clients and bound models support concurrent use. Client configuration is
  immutable; callback captures and caller-supplied HTTP clients remain shared and
  application-owned. Sessions do not close shared HTTP clients or login sessions.
- Remove the old combined adapter `Config`/`New` surface in the same cutover.

Use these provider-independent interfaces in `sdk/model`:

```go
type Config interface {
    ProviderID() string
}

type Client interface {
    ProviderID() string
    SelectModel(Config) (Model, error)
}

func NewClientSet(clients map[string]Client) (*ClientSet, error)
func (s *ClientSet) Select(name string, config Config) (Model, error)
func (s *ClientSet) All() map[string]Client
```

Each adapter's typed `ModelConfig` implements `model.Config`. Its client checks
the concrete configuration type, validates supported structural settings, and
snapshots the configuration in `SelectModel`. `ClientSet.Select` validates the name
and configuration and delegates binding to that client. It never reads secrets
or performs inference. Custom adapters may implement these interfaces. `ClientSet.Owns(model)` checks
registry binding provenance for harness gateway validation; the binding metadata
remains private and does not constitute an authorization boundary.

Return the existing `model.Model` from `Select`; do not introduce a redundant
public `model.Selection` wrapper. This preserves `AgentParameters.Model`, the
core execution interface, custom model implementations, and existing update APIs.

`NewClientSet` copies the input map, rejects empty/whitespace-only names and nil
clients, and retains exact, case-sensitive names without trimming them. Client
objects may be shared under different names. The set has no mutation methods;
`All` returns an owned map containing shared client references. An empty set is
valid; selection of an absent name fails. Nil set access behaves as an empty set.

Go checks typed configuration fields. Name lookup and client/config pairing are
runtime checks before network access. Missing clients, wrong configuration types,
and invalid structural settings return errors; there is no guessing or fallback.
Do not promise compile-time checks for model-name availability, arbitrary setting
values, or provider-side deprecations. A Go `Deprecated:` marker does not itself
prevent compilation.

## Agent integration and runtime changes

Add `Clients *model.ClientSet` to `sdk.Agent`. Expose the effective immutable set
through `Session.Clients()`, `ConfigurationContext.Clients()`, and agent-bearing
model/tool callback contexts, including `tool.Context.Clients()`. Forward these
accessors from the invoking agent's snapshot; do not use global client state.
Keep registry implementation and callback/client state out of serialized metadata.

Root nil clients means an empty set. A child recipe with nil clients inherits
its parent's effective set at preparation/spawn; an explicit empty set suppresses
inheritance. Capture the effective set in prepared definitions and snapshots,
including shared recipe graphs with different parent sets. Client registrations
remain fixed for the session; adding/removing clients is outside this update.
Preserve custom `model.Model` use without requiring a client set.

```go
client, err := openai.NewClient(openai.ClientConfig{})
if err != nil {
    return err
}
clients, err := model.NewClientSet(map[string]model.Client{
    "company": client,
})
if err != nil {
    return err
}
initial, err := clients.SelectModel("company", openai.ModelConfig{
    Model: "gpt-6.1-sol",
    ReasoningEffort: "high",
})
if err != nil {
    return err
}
agent := &sdk.Agent{
    Name: "assistant",
    Clients: clients,
    Parameters: agentctx.AgentParameters{Model: initial},
}
```

Persistent changes use existing `Session.Update`:

```go
next, err := session.Clients().SelectModel("company", openai.ModelConfig{
    Model: "another-model",
    ReasoningEffort: "low",
})
if err != nil {
    return err
}
operation, err := session.Update(ctx, sdk.AgentUpdate{
    Parameters: sdk.AgentParametersUpdate{Model: &next},
})
if err != nil {
    return err
}
if _, err := operation.Wait(ctx); err != nil {
    return err
}
```

Changing provider/account/endpoint selects a different registered name and its
typed configuration. Replace the full model configuration rather than carrying
settings from the previous provider. Invalid selections/updates leave existing
state intact. Apply updates at existing safe turn boundaries; pin the model for
an in-flight call. Keep native history and existing cross-provider replay rules.

Automatic routing uses existing `Configure`; its `c.Clients().SelectModel(...)` result
is returned as an `AgentParametersUpdate.Model` override for that turn. It does
not alter the persistent baseline. Add no second model-selection callback.

## Credentials and custom authentication

```go
// package provider
type AuthenticateFunc func(context.Context, *http.Request) error

type ConnectionConfig struct {
    Credential credential.Config
    Authenticate AuthenticateFunc
    Gateway *GatewayConfig
}

type GatewayConfig struct {
    URL string
    Credential credential.Config
    Authenticate AuthenticateFunc
}

// package credential
func FromFunc(func(context.Context) (string, error)) Config
```

- Zero direct configuration means standard provider environment credentials.
  `Environment` with an empty `Variable` has the same behavior; an explicit
  variable selects only that variable. Preserve Google's ordered aliases and
  reject the first present value if invalid. Never fall back to a keychain.
- Keep explicit `Keychain`; add callback and `None` sources; remove `Auto` and
  separate proxy-auth types. `FromFunc` creates an immutable callback reference
  inside the configuration; reject nil callbacks. Do not add command helpers.
- Resolve keys before each authenticated HTTP request, including token counting.
  Validate values, honor cancellation, and permit concurrent calls. Developers
  own callback caching/refresh. Keep keys and arbitrary callback error text out
  of displayed errors while preserving error/cancellation identity.
- A custom `Authenticate` replaces credential resolution and runs after ordinary
  headers are finalized, immediately before sending. It may inspect the request
  and apply headers/cookies/signatures but must preserve destination, method,
  and payload. It must honor cancellation and support concurrent calls. Reject
  explicit `Credential` plus `Authenticate`; the zero credential is implicit.
- Gateway mode rejects direct `Credential` or `Authenticate` at the outer level.
  Its own authentication must explicitly select a named environment variable,
  keychain, callback, custom authentication function, or `None`. Restrict `None`
  to literal loopback gateways; direct unauthenticated mode is not added.
- Preserve authenticated HTTPS for remote gateways, endpoint override rejection,
  no redirects, no upstream credential lookup, and no direct-access fallback.
  Preserve provider-native protocol formatting and keychain account names,
  including `proxy` for gateway keychain storage.
- Retain caller HTTP-client hooks for TLS/mTLS and transport-level behavior.
  Browser/2FA setup and refresh are developer-owned. Never launch login UI during
  construction or add implicit authentication retries. Do not add raw secrets
  to configuration structs. SDK errors must not require CLI commands.
- Snapshot source/routing settings. Do not compare Go functions for equality or
  use reflection to infer callback identity; compare configured client identity
  when retaining host bindings. Remove the obsolete connection-policy `Equal`
  API, retaining owned configuration snapshots where inspection is needed.

## Coding harness and YAML cutover

Configure named clients, rather than provider-keyed credentials/proxy routes:

```yaml
session:
  clients:
    company:
      provider: openai
      connection:
        gateway:
          url: https://gateway.example/openai/v1
          credential:
            source: env
            variable: COMPANY_GATEWAY_TOKEN
    direct:
      provider: anthropic
      connection:
        credential:
          source: env
          variable: TEAM_ANTHROPIC_API_KEY
defaults:
  model:
    client: company
    id: gpt-6.1-sol
    reasoning_effort: high
```

- Add `code.ClientDefinition{Provider, BaseURL, Connection}` and
  `code.Config.Clients map[string]code.ClientDefinition`. Replace host
  `Bindings.Connection` with `Bindings.Clients *model.ClientSet`; the same applies
  to YAML session options. A host set replaces project clients completely.
- An omitted/nil project clients map creates environment-default clients named
  after compiled providers. A supplied map replaces that default map completely.
  Infer an omitted model client only when exactly one effective client exists;
  otherwise require an explicit client. Model IDs remain explicit.
- Replace `ModelDefinition.Provider` and `.BaseURL` with `.Client`; move endpoint
  configuration to client definitions. Keep harness model options and overrides,
  validate them against the selected client's provider, and produce that
  provider's typed model configuration. Selecting a different client clears
  inherited provider-specific reasoning/options before applying explicit new
  settings; retain generic model fields under existing merge rules.
- Bind roots, file children, and compaction models through the same client set.
  Preserve custom root models/resolvers for direct sessions. In sessions with
  gateway clients retain built-in root/resolver binding requirements; compiled
  helpers must use models bound through the selected registry. Identify registry
  bindings by private bound-model metadata, not by comparing callback functions.
- Keep the selected registry stable across reloads. Reuse clients when project
  client definitions are unchanged; reject changes to client names, providers,
  endpoints, or authentication source settings until a new session. Models and
  generation settings may change. Host sets are compared by object identity.
- Replace `LoadConnectionConfig` with `LoadClientDefinitions`, which returns owned
  configuration without creating clients, reading secrets, or invoking callbacks.
  YAML supports built-in credential sources only, with no function, command,
  custom HTTP-client, or custom authentication declarations.
- Reject legacy `session.credentials`, `session.proxy`, model `provider`/`base_url`,
  and `source: auto`. Rename CLI `--provider` to `--client`; retain `--model` and
  let `--base-url` override only the selected direct client's endpoint, rejecting
  gateway overrides. The `providers` command still lists compiled adapter kinds.
- Auth status reports each configured client name and provider plus source/route
  metadata, never retrieving a key or invoking callbacks. Default status checks
  environment presence only; explicit keychain status inspects metadata only.
  Keep explicit keychain management commands in harness documentation.
- Migrate all Go callers, YAML/templates, CLI examples, deployment fixtures, and
  scripts. Do not retain superseded aliases or legacy parsing fallback.

## Documentation and validation

Update the first-agent tutorial to construct one client, a named client set, and
a typed initial model through `Select`. Follow it with an explicit environment
variable example and explain the environment-only default. Put custom retrieval,
request authentication, optional keychain access, gateway setup, client reuse,
and runtime model switching in Advanced. Remove ZLC instructions from SDK guides.
Update obsolete credential statements in security documents without changing the
isolation architecture.

Design concrete tests first and obtain the repository-required independent test
review before production implementation, followed by a separate implementation
review. Use deterministic callbacks, fake models, and local HTTP fixtures:

- Environment defaults/aliases, explicit variables, missing/invalid values,
  rotation, no implicit keychain reads, explicit keychain behavior.
- Key and authentication callbacks: no construction-time invocation, context
  cancellation, concurrency, header ordering, returned-value validation, and
  sanitized errors. Assert no provider network request after authentication fails.
- Gateway authentication/restrictions, no upstream key reads or direct fallback,
  native protocol preservation, and client/config snapshot ownership.
- Client-set copies, missing/nil clients, runtime config mismatch, same-provider
  connections with different accounts/endpoints, client inheritance, and custom
  model use without a registry.
- Persistent/per-turn model changes, safe in-flight behavior, unchanged baseline
  after invalid updates, typed options, history continuity, and client reuse.
- Harness/YAML/CLI selection, mixed providers, child/compaction binding, host
  overrides, reload rejection, legacy config errors, and metadata-only status.

Run focused tests first, then `go test -race ./...`, `go vet ./...`, provider-tag
CLI tests, `sh scripts/check-builds.sh`, affected module checks, and documentation
generation/build/link checks. Compile runnable examples. No paid inference, live
secret-manager access, or new sandbox/network deployment is required.
