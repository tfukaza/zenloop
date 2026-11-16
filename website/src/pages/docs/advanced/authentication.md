---
layout: ../../../layouts/Docs.astro
title: "Provider clients and authentication"
---

# Provider clients and authentication


Configure reusable named provider clients, custom credentials, gateways, and runtime model selection.

## Detailed contract and examples

## Advanced provider authentication

Provider clients own transport and authentication. Models own generation settings.
Register a client once and select many models through its name. Client construction,
model binding, and selection validate configuration without reading secrets or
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

## Reuse and runtime selection

```go
clients, err := model.NewClientSet(map[string]model.Client{
    "company": client,
})
if err != nil {
    return err
}
initial, err := clients.Select("company", anthropic.ModelConfig{
    Model: "your-model-id",
    Effort: "high",
})
if err != nil {
    return err
}
root := &sdk.Agent{
    Name: "assistant",
    Clients: clients,
    Parameters: agentctx.AgentParameters{Model: initial},
}
```

Use `session.Clients().Select(name, typedConfig)` to select another registered
connection or model. Pass the result in
`session.Update(ctx, sdk.AgentUpdate{Parameters: sdk.AgentParametersUpdate{Model: &next}})`
and wait on the returned operation. Existing in-flight calls keep their model;
updates apply at safe turn boundaries. Inside `Configure`, use `c.Clients()` and
return a model override for just that turn. The persistent baseline stays intact.

Names are exact and case-sensitive. Go checks configuration fields; client/name
lookup and concrete provider/config pairing are checked before network access.
`All` returns an owned map with shared client objects. Registrations stay fixed
for a session. Nil child registries inherit their parent's effective set; an
explicit empty set suppresses inheritance. Custom `model.Model` implementations
remain usable without a registry.

Client registries and callbacks are routing APIs, not security boundaries. Code
with the application's permissions can access its environment or call its secret
retriever. See the separate [isolation architecture](https://github.com/tfukaza/zenloop/blob/main/docs/isolation-architecture.md)
for proposed deployment boundaries.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/model/).


## Continue reading

- [Deterministic agent teams](/docs/advanced/orchestration/)

