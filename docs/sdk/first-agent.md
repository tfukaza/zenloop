# Your first SDK agent

Create one reusable provider client, select one model with typed generation settings, and pass that model to Agent.Parameters.Model. Set OPENAI_API_KEY before running. Client construction and model selection validate configuration without inference or secret reads; requests read environment credentials with no keychain fallback. Session owns execution.

[Read the runnable Go example](../../sdk/examples/first-agent/main.go).

<!-- go:example -->

## Choose an explicit credential variable

The example uses `OPENAI_API_KEY`. Provider clients read environment credentials
per request and never fall back to a keychain. For application code, strongly
prefer naming the required variable explicitly:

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

Set `TEAM_OPENAI_API_KEY` in your application environment before starting work.
Constructing clients and selecting models reads no secrets and makes no request.
Use [advanced provider authentication](../code/provider-authentication.md) for custom
key retrieval, request signing, browser-backed authentication, optional keychains,
and gateways.

Next, [add tools](tool-assistant.md) or [build an agent team](agent-team.md).
