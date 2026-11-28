# Provider clients, authentication, and model selection

Status: historical discussion draft, November 14, 2026. Superseded by the
[finalized implementation plan](../plans/provider-client-model-api-plan.md). The
alternatives below are retained as discussion history, not the current SDK
contract or implementation requirements.

## Scope

Separate ordinary backend credential configuration from agent security design.
This change concerns authentication, provider connections, typed model settings,
and changing models during a session. Execution isolation, sandbox services,
transparent interception, and deployment security remain separate work. See the
[isolation architecture](../code/isolation-architecture.md) for that discussion.

The SDK must remain independent of the coding harness. SDK tutorials should not
require or recommend ZLC authentication commands.

## Direction so far

- A provider client owns endpoint selection, authentication, and HTTP transport.
- A typed model configuration owns model ID, generation settings, and
  provider-specific options.
- An agent references available clients and selects its model separately.
  Clients can be shared by multiple agents and reused across model changes.
- A client represents a configured connection, not a global vendor singleton.
  Two OpenAI-compatible services or two accounts can use separate client instances.
- Keep provider-specific model structures and typed options. Do not replace them
  with an untyped options map or flatten them into a universal settings structure.
- Keep the existing core `model.Model` execution interface and a custom-model
  extension path; the exact public binding API is still under discussion.

## Credentials and request authentication

Environment credentials are the default. Omitted configuration reads standard
provider environment names without falling back to the OS keychain. Preserve
Google's existing ordered environment aliases; the first present value must be
valid rather than falling through after an invalid value.

Explicit environment configuration selects one variable. Keychain access and
gateway use are opt-in. Remove `credential.Auto` in the eventual cutover.

Two callback surfaces have been proposed:

```go
// Obtain a key; the adapter applies its normal authentication format.
func credential.FromFunc(
    fn func(context.Context) (string, error),
) credential.Config

// Apply custom authentication to a fully constructed outgoing request.
type AuthenticateFunc func(context.Context, *http.Request) error
```

Illustrative connection types:

```go
// package provider
type ConnectionConfig struct {
    Credential   credential.Config
    Authenticate AuthenticateFunc
    Gateway      *GatewayConfig
}

type GatewayConfig struct {
    URL          string
    Credential   credential.Config
    Authenticate AuthenticateFunc
}
```

Proposed behavior:

- Default direct authentication uses environment credentials. A custom
  `Authenticate` replaces that built-in behavior; reject combinations with an
  explicitly configured `Credential`.
- `FromFunc` supports developer-owned secret-manager or identity integrations.
  The callback returns the provider key, not an assumed universal credential ID.
- Resolve keys or invoke request authentication before each HTTP request, not
  during model/client construction. Constructors validate configuration only.
- Pass the request context, allow concurrent calls, and leave caching and refresh
  to the developer's implementation. Reject nil credential callbacks during
  validation. Preserve cancellation and error identity while sanitizing displayed
  authentication errors.
- Apply request authentication after ordinary headers are constructed. The hook
  may inspect the request and apply authentication, but must preserve destination,
  method, and payload. Keep custom transport behavior in the HTTP client hook.
- Browser login and 2FA are developer-owned setup, with session/token refresh
  reused by callbacks. The SDK does not open browsers automatically during
  construction or automatically retry model requests after authentication failure.
- Retain `HTTPClient` customization for TLS, mutual TLS, cookie handling, or
  transport-level authentication exchanges.
- Do not restore command-based credential helpers in this update.

A custom URL must still implement the protocol of the chosen adapter. A different
API protocol requires a custom model implementation.

Gateways use their own explicit credential or authentication callback and never
read upstream provider credentials. Preserve authenticated HTTPS for remote
gateways, redirect rejection, and no fallback to direct access. Explicit
unauthenticated gateway access remains limited to literal loopback addresses.
Keep existing keychain accounts, including the gateway account `proxy`.

## Provider client and typed model association

Illustrative client construction:

```go
client, err := openai.NewClient(openai.ClientConfig{
    BaseURL: "https://llm.company.example/v1",
    Connection: provider.ConnectionConfig{
        Credential: credential.FromFunc(fetchAPIKey),
    },
})
if err != nil {
    return err
}
```

The latest discussed association uses named client references and a typed config:

```go
agent := &sdk.Agent{
    Name: "assistant",
    Clients: map[string]model.Client{
        "primary": client,
    },
    Parameters: agentctx.AgentParameters{
        Model: model.Selection{
            Client: "primary",
            Config: openai.ModelConfig{
                Model: "review-model",
                ReasoningEffort: "high",
                MaxOutputTokens: 4096,
                Options: openai.Options{},
            },
        },
    },
}
```

Here `model.Selection.Config` would accept provider-specific configuration
implementations. `model.Client` and that configuration interface have not yet
been specified. This example describes the desired association, not final Go
declarations.

Model changes replace the complete typed selection, retaining client connection
and authentication state. Preserve explicit `Session.Update` and per-turn
`Configure` as control points rather than adding a redundant selector callback.
Pin the effective selection for an individual model call; updates affect a
subsequent call. Switching providers must respect history, native continuation
data, tool capabilities, and context limits rather than assuming interchangeability.

### Open question: compile-time association

A named heterogeneous client map cannot by itself make the Go compiler prove
that `"primary"` is an OpenAI client. The example above requires runtime mismatch
validation before network I/O.

A possible alternative is a provider-specific selection constructor:

```go
selection, err := client.SelectModel(openai.ModelConfig{
    Model: "review-model",
    ReasoningEffort: "high",
})
```

A concrete OpenAI client's `Select` method can accept only `openai.ModelConfig`;
passing `anthropic.ModelConfig` would fail to compile. It can produce a common
selection handle that retains the client reference and typed settings, without
performing inference. That handle can still be replaced during a session.

This alternative is not yet chosen. The developer subsequently pointed out that
making a bound selection the sole agent API loses the explicit available-client
set. Preserve the distinction between available clients and the current model
choice. A selection is effective for one model call, not necessarily the whole
session. A typed selection constructor may help, but does not replace designing
the client set and its runtime selection semantics.

A heterogeneous map addressed by string cannot establish the selected client's
concrete type at compile time. Typed configuration fields can still be checked
by Go while registry lookup and client/config compatibility are validated before
requests. Other possibilities, not yet chosen, include typed client references
or a provider-specific client-set structure. Do not claim complete compile-time
pairing from string-keyed lookup.

### Latest proposal: client object set plus typed factories

Keep the client's concrete type when creating a selection, and store the actual
client objects in the agent's allowed set rather than assigning string aliases:

```go
initial, err := openaiClient.SelectModel(openai.ModelConfig{
    Model: "initial-model",
    ReasoningEffort: "high",
})
if err != nil {
    return err
}

agent := &sdk.Agent{
    Clients: model.NewClientSet(openaiClient, anthropicClient),
    Parameters: agentctx.AgentParameters{Model: initial},
}
```

Each adapter's `Select` accepts only its own configuration and returns a common
`model.Selection` handle. A selection retains its originating client and a
snapshot of configuration. Its construction performs no authentication or
inference. A later selection may change model IDs or switch to another client
already in the set; `Session.Update` and per-turn `Configure` remain the control
points. The client set does not fix the session to its initial model.

This combines two separate checks: Go checks the configuration type at the typed
factory call; the runtime checks that the selection's client belongs to the
agent's allowed set. The latter depends on runtime objects and cannot generally
be proved at compile time. Set membership must use client-instance identity, not
just provider name, because separate accounts/endpoints can share a protocol.

No source generator or generic agent type is required. A standalone Go compiler
experiment confirmed that heterogeneous client storage and selection switching
work, while passing an Anthropic configuration to an OpenAI factory fails to
compile. Concrete interfaces, set lifecycle, and configuration validation remain
to be specified before implementation. This is the latest proposal, not an
implemented or finalized API.

### Client discovery helper

The developer also proposed a helper returning an agent's registered clients,
so update logic does not need to capture the original client variables. A possible
API is `Session.Clients()` plus the same accessor on callback/tool contexts,
returning the invoking agent's read-only client-set view. Listing clients exposes
registered objects to trusted application code, not serialized credentials to
the model. The view must not permit changing registrations or retained settings.

A generic free function such as
`model.FindClient[*openai.Client](c.Clients())` could retrieve a concrete client,
then its typed `Select(openai.ModelConfig{...})` would retain compile-time
configuration checking. Lookup reports missing or ambiguous matches; multiple
instances of the same client type need an explicit registered identifier. Exact
helper signatures and naming are not finalized. Provider-name constants were
also suggested; a discovery helper may avoid needing them for ordinary Go use.

### Runtime model changes

Generate a new selection through an already-available client, then replace the
baseline selection using `Session.Update`. Changing model ID or generation
settings uses the same client; changing provider/account/endpoint uses another
client object in the set. A full selection replacement avoids carrying settings
from the old provider into the new provider's configuration.

The existing update handle's `Wait(ctx)` returns `(*Task, error)` and reports
application of the queued patch. Apply at a safe turn boundary without altering
an in-flight model request. The client-set update/lifecycle contract is still
open; this flow does not require changing the set.

For automatic routing, the existing `Configure` callback may generate and return
a different typed selection for the current turn. That override does not change
the baseline; `Session.Update` is the persistent change mechanism. Preserve the
current selection if a proposed update fails validation, and validate selected
client membership before any model request.

Compile-time guarantees cover configuration types and fields that no longer
exist. Go's `Deprecated:` documentation marker alone does not prevent compilation;
model-name availability, setting values, and provider-side deprecations still
require runtime validation. Selection factories must not claim to validate all
provider constraints without making a request.

## Harness migration and documentation

The developer chose to redesign the coding harness's Go and YAML configuration
along with the SDK, rather than retain the old shared credentials/proxy layout.
The earlier plan proposed `session.connections.<provider>`; the client/selection
split now requires revisiting its exact shape, including named connections to
the same vendor. Model settings must select the intended configured client.

Callbacks remain Go-only. YAML must not execute arbitrary credential functions
or commands. Bind root, child, and compaction models consistently. Preserve
configuration snapshots, session reload policy, and metadata-only credential
status reporting, with no secret retrieval or callback invocation during status.
Migrate repository callers and examples in one cutover without compatibility
aliases or legacy configuration fallback.

Keep the first-agent tutorial minimal, followed by a focused explicit-environment
example. Put custom retrieval, request authentication, optional keychain use,
gateway configuration, and provider-client reuse in Advanced documentation.
Update obsolete credential descriptions without redesigning isolation here.

## Validation to include in the final plan

Use deterministic callbacks and local HTTP fixtures, with no paid inference or
live cloud credentials. Cover environment-only defaults, zero implicit keychain
access, credential rotation, callback cancellation/concurrency/error handling,
request authentication ordering, gateway behavior, typed configuration matching,
client reuse, model changes, and harness binding/reload/status behavior.

For compile-time association, demonstrate both accepted configurations and a
mismatched provider configuration that cannot compile. Complete independent
test-design and implementation reviews, Go/race/build checks, example compilation,
and documentation build/link checks during implementation.

## SDK comparisons consulted

- [OpenAI Agents SDK models and providers](https://developers.openai.com/api/docs/guides/agents/models): agent-level selection and run-level overrides, with provider/transport configuration separate.
- [OpenAI ModelProvider](https://openai.github.io/openai-agents-python/ref/models/interface/#agents.models.interface.ModelProvider): resolves a model name into a model; provider configuration is supplied through the run configuration.
- [OpenAI MultiProvider](https://openai.github.io/openai-agents-python/ref/models/multi_provider/): maps model-name prefixes to configured providers, resolving the association at runtime.
- [Pydantic AI models and providers](https://pydantic.dev/docs/ai/models/overview/): provider authentication/connection state separated from model configuration.
- [Pydantic AI model selection](https://pydantic.dev/docs/ai/capabilities/select-model/): a callback returns a model name or model object before each logical model request, with reuse of resolved providers/models. It does not require one fixed model for the session.
- [LangChain models](https://docs.langchain.com/oss/python/langchain/models): middleware selects configured model objects before model calls; the objects may be supplied through application state or captured by the routing function, rather than a mandatory agent client registry.

These examples show different ownership patterns. They support runtime model
selection, but do not establish a universal convention of clients stored directly
on the agent or a static proof of heterogeneous client/config associations.
