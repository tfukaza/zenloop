---
layout: ../../../layouts/Docs.astro
title: "Provider clients and authentication"
---

# Provider clients and authentication


Configure reusable named provider clients, custom credentials, gateways, and runtime model selection.

## Detailed contract and examples

## Advanced provider authentication

Provider clients own transport and authentication. Models own generation settings.
Select one model directly from a client for the common case, or reuse that client
for several models. Named registries support multiple connections. Construction
and model selection validate configuration without reading secrets or
making network requests. Clients support concurrent use and remain application-owned.

## Environment credentials

The default reads the standard provider environment variable before every request,
including token counting. There is no keychain fallback. Prefer naming the variable
explicitly so deployment requirements are clear:

```go
client, err := openai.NewClient(openai.ClientConfig{
    Connection: provider.ConnectionConfig{
        Credential: credential.Config{
            Source: credential.Environment,
            Variable: "TEAM_OPENAI_API_KEY",
        },
    },
})
```

Default names are `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `GOOGLE_API_KEY` followed
by `GEMINI_API_KEY`, and `INCEPTION_API_KEY`. An empty environment variable is
present but invalid; Google does not fall through to its second alias if the
first is present and invalid. `Environment` with no variable uses these defaults.

## Dynamic key retrieval

Use a callback when an application obtains or refreshes credentials dynamically:

```go
client, err := openai.NewClient(openai.ClientConfig{
    Connection: provider.ConnectionConfig{
        Credential: credential.FromFunc(func(ctx context.Context) (string, error) {
            return secrets.APIKey(ctx, "production/openai")
        }),
    },
})
```

The callback runs per request, receives cancellation, and may run concurrently.
The application owns caching and refresh. Returned keys are validated; displayed
errors omit arbitrary callback error text while preserving `errors.Is` and
`errors.As`. Configuration does not contain literal API keys or command helpers.

## Custom request authentication

For cookies, request signing, or browser/2FA-backed login, establish login state
in the application and provide a request callback. `login` below represents your
own authentication integration:

```go
client, err := openai.NewClient(openai.ClientConfig{
    BaseURL: "https://models.example/v1",
    Connection: provider.ConnectionConfig{
        Authenticate: func(ctx context.Context, request *http.Request) error {
            cookie, err := login.Cookie(ctx)
            if err != nil {
                return err
            }
            request.AddCookie(cookie)
            return nil
        },
    },
})
```

`Authenticate` replaces key resolution and runs after ordinary headers are set,
immediately before sending. Preserve the URL, method, and payload. Honor context
cancellation and synchronize shared login state. Do not specify an explicit
`Credential` together with `Authenticate`. Constructors never open a browser,
prompt for 2FA, or retry authentication implicitly. `HTTPClient` remains available
for custom transports, TLS, and mTLS.

## External gateways and explicit keychain access

Each client can route native provider requests through its own gateway:

```go
client, err := anthropic.NewClient(anthropic.ClientConfig{
    Connection: provider.ConnectionConfig{
        Gateway: &provider.GatewayConfig{
            URL: "https://gateway.example/anthropic",
            Credential: credential.Config{
                Source: credential.Environment,
                Variable: "COMPANY_GATEWAY_TOKEN",
            },
        },
    },
})
```

Gateway mode does not read upstream provider credentials or fall back to direct
access. Authenticate remote gateways over HTTPS. Gateway redirects and BaseURL
overrides are rejected. Gateway authentication must explicitly select a named
environment variable, callback, keychain, custom request authentication, or
`credential.None` for literal loopback addresses only. Provider-native payloads
and protocol headers are preserved.

Keychain access is optional and explicit: use
`credential.Config{Source: credential.Keychain}`. It requires a supported,
available, unlocked OS store. Direct clients use their provider account; gateways
use account `proxy`, under service `com.zenloop.api-keys`. Existing entries need
no migration. This source may require OS setup and is unsuitable as an implicit
fallback for automated workflows.

## Multiple models from one provider

One client can select several models. An agent uses one selected model per model
call. The first-agent tutorial needs only one client and one model; no registry
is required for either fixed selection or reuse of one client.

```go
client, err := openai.NewClient(openai.ClientConfig{})
if err != nil { return err }
initial, err := client.SelectModel(openai.ModelConfig{Model: initialModelID})
if err != nil { return err }
next, err := client.SelectModel(openai.ModelConfig{Model: nextModelID})
if err != nil { return err }
root := &sdk.Agent{Parameters: agentctx.AgentParameters{Model: initial}}
```

After constructing a session, change its baseline model and wait for the operation:

```go
operation, err := session.Update(ctx, sdk.AgentUpdate{
    Parameters: sdk.AgentParametersUpdate{Model: &next},
})
if err != nil { return err }
if _, err := operation.Wait(ctx); err != nil { return err }
```

Updates apply at safe turn boundaries. Existing in-flight calls keep their model.
The [complete single-provider example](https://github.com/tfukaza/zenloop/blob/main/examples/docs/models/main.go) executes
two independent tasks with different models from one OpenAI client:

```sh
export OPENAI_API_KEY=...
export ZENLOOP_MODEL=your-first-openai-model
export ZENLOOP_NEXT_MODEL=your-second-openai-model
go run ./examples/docs/models
```

## Multiple models from multiple providers

Create one client per connection and register them under application-chosen names:

```go
openaiClient, err := openai.NewClient(openai.ClientConfig{})
if err != nil { return err }
routerClient, err := openrouter.NewClient(openrouter.ClientConfig{})
if err != nil { return err }
clients, err := model.NewClientSet(map[string]model.Client{
    "direct": openaiClient,
    "router": routerClient,
})
if err != nil { return err }
initial, err := clients.SelectModel("direct", openai.ModelConfig{Model: openaiModelID})
if err != nil { return err }
root := &sdk.Agent{
    Clients: clients,
    Parameters: agentctx.AgentParameters{Model: initial},
}
```

Select another model through the running session's registry, then apply the same
`Session.Update` shown above:

```go
next, err := session.Clients().SelectModel("router", openrouter.ModelConfig{
    Model: openrouterModelID,
})
if err != nil { return err }
```

The [complete multiple-provider example](https://github.com/tfukaza/zenloop/blob/main/examples/docs/providers/main.go)
uses OpenAI followed by OpenRouter:

```sh
export OPENAI_API_KEY=...
export OPENROUTER_API_KEY=...
export ZENLOOP_MODEL=your-openai-model
export ZENLOOP_NEXT_MODEL=your-openrouter-model
go run ./examples/docs/providers
```

Both runnable examples explicitly clear the working context between independent
tasks with `session.EditContext` and `c.Editor.Select()`. This avoids carrying
opaque reasoning into an incompatible model. For a continuing conversation,
portable history follows the existing replay rules; incompatible reasoning returns
an error. Use an explicitly requested [context reset](/docs/sdk/context/) when needed.
Model selection never silently discards retained reasoning.

## Per-turn model selection

A `Configure` callback can return a model override for one turn. This leaves the
persistent baseline unchanged. Capture a reusable client for single-provider
selection, or use the invoking agent's registry for named connections:

```go
root.Callbacks.Configure = func(c sdk.ConfigurationContext) (sdk.AgentUpdate, error) {
    next, err := c.Clients().SelectModel("router", openrouter.ModelConfig{
        Model: openrouterModelID,
    })
    if err != nil { return sdk.AgentUpdate{}, err }
    return sdk.AgentUpdate{
        Parameters: sdk.AgentParametersUpdate{Model: &next},
    }, nil
}
```

Install callbacks on the recipe before constructing the session. Applications
own selection policy; this callback example always chooses the named model.
History portability still applies to per-turn overrides.

Names are exact and case-sensitive. Go checks configuration fields; client/name
lookup and concrete provider/config pairing are checked before network access.
`All` returns an owned map with shared client objects. Registrations stay fixed
for a session. Nil child registries inherit their parent's effective set; an
explicit empty set suppresses inheritance. Custom `model.Model` implementations
remain usable without a registry.

Client registries and callbacks are routing APIs, not security boundaries. Code
with the application's permissions can access its environment or call its secret
retriever. See [container deployment and tool isolation](/docs/advanced/tool-workers/)
for the three execution tiers, a working Compose deployment, and OpenShell placement.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/model/).


## Continue reading

- [Deterministic agent teams](/docs/advanced/orchestration/)
- [Tracing and telemetry](/docs/advanced/tracing/)
- [Container deployment and tool isolation](/docs/advanced/tool-workers/)

