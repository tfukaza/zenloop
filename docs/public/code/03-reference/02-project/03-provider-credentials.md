---
slug: harness/deployment
api: sdk/credential
aliases:
  - credentials
---

# Provider credentials

Code resolves provider credentials through the selected client. Environment variables are the default for unattended runs. Use the keychain explicitly for a local installation, or configure a gateway and its own credential for a hosted deployment. The client reads credentials when it sends a request.

## Credential settings

| Setting or command | Behavior |
| --- | --- |
| `session.clients.<name>.connection.credential.source` | Selects `env` or `keychain` for a direct provider connection. |
| `credential.variable` | Uses an explicit environment variable instead of the provider default. |
| `connection.gateway` | Sets the gateway URL and its separate credential source. |
| `zlc auth login` / `logout` | Adds or removes a local keychain entry. |
| `zlc auth authorize` | Verifies that the executable can read a keychain entry unattended. |
| `zlc auth status` | Reports credential source and presence without reading keys. |

Environment variables are the default for unattended applications. No keychain
fallback is used. Configure source references per named client in `.zenloop/config.yaml`:

```yaml
session:
  clients:
    company:
      provider: anthropic
      connection:
        credential:
          source: env
          variable: TEAM_ANTHROPIC_API_KEY
defaults:
  model:
    client: company
    id: claude-haiku-4-5
```

An omitted clients map creates environment-default clients named after compiled
providers. An explicit map replaces those defaults completely; an empty map stays
empty. Specify the model client unless exactly one is registered. Standard
variables are `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `GOOGLE_API_KEY` followed by
`GEMINI_API_KEY`, `INCEPTION_API_KEY`, and `OPENROUTER_API_KEY`. The first present variable must be
valid. Values are resolved per request, including token counting. Constructors
and auth status do not retrieve credentials. Automatic `.env` loading is unsupported.

Use `source: keychain` only when explicitly choosing the optional OS store. The
CLI login commands below manage entries but do not change which source a client
uses. `source: auto` is unsupported.

## External gateway

```yaml
session:
  clients:
    company:
      provider: anthropic
      connection:
        gateway:
          url: https://gateway.example/anthropic
          credential: {source: env, variable: COMPANY_GATEWAY_TOKEN}
defaults:
  model: {client: company, id: claude-haiku-4-5}
```

Gateways receive provider-native requests and own upstream credentials. Gateway
keys use Bearer authentication; native protocol headers are preserved. Include
`/v1` in OpenAI and Inception API roots where required. Remote gateways require
HTTPS and explicit authentication. `source: none` is restricted to literal
loopback endpoints. Redirects, endpoint overrides, upstream-key lookup, and direct
fallback are forbidden. Custom harness root models/resolvers are rejected when
any gateway is configured; compiled helpers must be selected through the same
registry. This routing rule does not enforce OS isolation.

Root, file children, and compaction models share the effective registry. Host
`Bindings.Clients` / `codeyaml.SessionConfig.Clients` replaces project clients.
Reloads retain the registry: changes to names, providers, endpoints, or credential
sources require a new session. Model settings and credential values may change.
`session.credentials`, `session.proxy`, and model `provider`/`base_url` are rejected.
Use `--client NAME`; `--base-url` can override a selected direct client only.

## Local login

```sh
zlc auth login openai
zlc auth authorize openai
zlc auth status --json
zlc auth logout openai
```

Use `anthropic`, `google`, `inception`, or `openrouter` for other compiled providers. Login prompts
with terminal echo disabled and replaces that provider's local entry. Piped input
requires `zlc auth login openai --stdin`; there is no key-valued flag or
positional argument. Login validates the input but makes no provider request.
Logout deletes only that provider's local entry; it does not revoke the key at the
provider or change environment variables. Use `proxy` to manage the gateway token.

Entries use service `com.zenloop.api-keys` and the provider name as account, with
one entry per provider. macOS uses Security.framework and the default local keychain (normally the login keychain),
without synchronization. Linux uses Secret Service over the session D-Bus and its
existing default collection. The keychain must already be available and unlocked;
ZenLoop does not show unlock dialogs or create a plaintext fallback. On macOS,
ordinary calls temporarily disable Security.framework interaction process-wide.
Explicit authorization permits approval dialogs instead. ZenLoop serializes its
native calls and restores the previous policy on every path.
Embedding applications with other keychain users must coordinate access to this
process-wide setting; the guard does not isolate them. Unlock the keychain
through your OS, or use an environment source for unattended use.

macOS keychain support requires CGO and Apple's native development tools. Linux
requires a running Secret Service and session bus. Environment sources and proxy access work without CGO and on platforms without a built-in keychain; requesting an unsupported keychain fails.

## macOS application identity and updates

Build and sign the CLI with a persistent code-signing identity to keep access
across updates. A stable filename alone is insufficient. Ad-hoc development
signatures can bind access to a particular binary hash, which changes on rebuild.
Apple describes the mechanism in its
[code-signing documentation](https://developer.apple.com/library/archive/technotes/tn2206/_index.html).

For local development, create a persistent self-signed **Code Signing** certificate
with the Certificate Assistant in Keychain Access, or use an existing signing
identity. Keep the certificate and its private key in your keychain and reuse
them for subsequent builds. Do not generate a new certificate on each build.
List available identities with `security find-identity -v -p codesigning`.

```sh
export ZENLOOP_SIGN_IDENTITY='YOUR_CERTIFICATE_NAME_OR_FINGERPRINT'
sh code/scripts/build-macos.sh -tags zenloop_anthropic
bin/zlc auth authorize anthropic
bin/zlc --client anthropic --model claude-haiku-4-5 \
  --prompt 'Summarize this project in three sentences.'
```

The helper builds with CGO enabled, signs with identifier `com.zenloop.cli`, and
verifies the signature before replacing `bin/zlc`. It accepts Go build flags,
rejects missing/ad-hoc signing identities, and preserves the prior binary on
failure. It does not create certificates, change trust settings, or modify
credential access rules. Local signatures use no timestamp service; release
automation, Developer ID distribution, and notarization remain future work.

Use the built executable for login, authorization, and runs. `go run` and unsigned
or ad-hoc rebuilds do not promise identity continuity. Changing the signing
identity can require approval again. SDK users must sign their own host
executable; a Go library cannot supply its caller's application identity.

`auth authorize PROVIDER` reads an existing key and verifies that a subsequent
read succeeds with dialogs disabled. It never prints the key, replaces it, or
calls the provider API. On macOS choose **Always Allow** when approving the signed
executable; temporary **Allow** may pass the first read but fail the unattended
verification. Existing entries saved by a different executable may need this
one-time approval. If access remains denied, manage that entry's Access Control
in Keychain Access for the intended application. Do not allow all applications.

Authorization never unlocks a store. On Linux it only checks existing Secret
Service access. Unsupported platforms return an unavailable-keychain error.
Normal runs, login, logout, and status never request permission dialogs.
The authorization call retains the caller's deadline, but a displayed synchronous
macOS dialog cannot be forcibly canceled by Go; the call finishes after the dialog
returns. Other callers may cancel while waiting for the serialized native gate.

## Inspecting configuration

`zlc auth status --json --cwd PATH` reads the project's configuration without
constructing models or contacting endpoints. Direct sources report a variable
name and `set`/`missing`, or keychain metadata. Empty variables count as `set`;
status does not validate credentials. Gateway entries report their route and gateway
authentication metadata, never upstream keychain entries or token values.

Keychain `present` means the entry exists, not that the executable can read it.
Use `auth authorize PROVIDER` or `auth authorize proxy` to verify native read
access. Login, authorize, and logout operate on keychain entries and leave
environment overrides unchanged.

## Go API

See [advanced provider authentication](../../../adk/03-reference/02-models/02-provider-authentication.md) for reusable
clients, typed model selection, callbacks, custom request authentication,
gateways, explicit keychain access, and runtime model switching. The SDK does
not load YAML. `LoadClientDefinitions` reads owned harness declarations without
constructing clients or retrieving credentials. YAML supports built-in sources,
not callbacks, commands, custom request authentication, or HTTP clients.

## Tool environments and isolation

Unsandboxed shells inherit the ZenLoop process environment and permissions.
Shell environment allowlist APIs and `--shell-env` have been removed. Keys loaded
by credential APIs are not automatically exported; credentials already present in
the process environment are inherited by unsandboxed commands.

These connection rules cover harness-managed model calls. Custom tools,
transports, and independently constructed SDK models remain application-owned.
Whole-process restrictions belong to the deployment. Individual tool sandboxes
retain their isolated environments; explicitly exposed host tools execute with
ZenLoop process permissions. See [execution isolation](../03-tools/03-command-sandboxing.md).

## Validation

Ordinary tests use fake keychain backends, local HTTP gateways, sentinel credentials,
and scripted native responses. They require neither personal secrets nor paid APIs.
Real keychain and live-provider checks remain separately opt-in.

The signed-update continuity test is opt-in on macOS with CGO:

```sh
ZENLOOP_SIGNING_TESTS=1 ZENLOOP_SIGN_IDENTITY='YOUR_SIGNING_IDENTITY' \
  go test ./sdk/credential -run TestSignedKeychainContinuity -count=1
```

It builds distinct fixture executables, verifies same-identity access across
updates and denial for an unrelated identity, and cleans up its isolated entry.
