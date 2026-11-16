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
Use [advanced provider authentication](/docs/advanced/authentication/) for custom
key retrieval, request signing, browser-backed authentication, optional keychains,
and gateways.
