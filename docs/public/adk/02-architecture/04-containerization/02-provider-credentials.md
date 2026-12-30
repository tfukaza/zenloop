---
slug: sdk/architecture/credentials
---

# Provider credentials

The application's provider client retrieves credentials when it sends a model request. A direct client can read the provider key from an environment variable, an explicitly selected system keychain, or application code. The client uses the credential for HTTP authentication and keeps it outside the conversation.

## Credential access

Tools running in the application process share its permissions. A shell launched there can inherit its environment. A separate tool worker receives the data in its tool calls and whatever files, environment, and network access its deployment grants. Keep provider keys outside the worker environment and any workspace it can read.

## Model gateways

A model gateway is a reverse proxy for provider requests. The application sends the provider’s native request to the gateway and authenticates with a separate gateway credential. The gateway decides which requests it will forward and supplies the upstream provider key. This keeps the provider key in the gateway while allowing the application to make requests covered by its gateway credential.

```mermaid
flowchart TD
accDescr: In a direct connection the application authenticates to the model provider. In gateway mode the application authenticates to the gateway, which holds the upstream provider key.
    App[Application] -->|Gateway credential| Gateway[Model gateway]
    Gateway -->|Provider key| Provider[Model provider]
    App -->|Direct with provider key| Provider
```

[Provider authentication](../../03-reference/02-models/02-provider-authentication.md)
