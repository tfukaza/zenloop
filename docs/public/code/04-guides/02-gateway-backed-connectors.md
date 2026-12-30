---
slug: harness/mcp-connectors
api: code/toolcontainer
label: Gateway-backed connectors
---

# Gateway-backed MCP connectors

Run authenticated MCP tools through a scoped gateway while the coding worker stays offline.

In managed container mode, Code keeps Bash, Python, file tools, and local stdio
MCP servers in its offline worker. A gateway-backed MCP server runs in a
separate container. Code launches it and reads its catalog and tool results over
stdio. Its only network peer is the approved Agentgateway container.

```text
Code ── tool RPC ── offline worker (writable checkout)
  └── MCP stdio ── connector ── HTTPS + scoped JWT ── Agentgateway ── HTTPS ── service
                                                         │
                                   OpenBao Agent renders upstream credential
```

The connector can exercise the service authority granted by its gateway routes.
The gateway holds the upstream credential. The connector has no checkout or
Docker socket. The offline worker can still edit host files in its mounted
checkout. Treat those changes as untrusted before executing them on the host.

## Configure the trusted deployment

Use the [operator bundle](../../../examples/deployment/mcp_connectors) with a
local Docker Engine 28 or newer on Linux or Docker Desktop and an accessible TLS-protected
OpenBao instance. The bundle pins OpenBao Agent and Agentgateway. It provides
profiles and a connector for read-only metadata from one GitHub repository. You
can use another stdio MCP server if its API client supports a configurable
upstream HTTPS URL and can send the connector's gateway JWT as a bearer token.

1. Prepare a private directory outside the checkout with `bootstrap`,
   `rendered`, and `gateway` subdirectories. Restrict access to the unprivileged
   UID and GID used by both services. Use memory-backed storage for rendered
   credentials in production. The gateway mounts `rendered` read-only. Only
   OpenBao Agent mounts `bootstrap`.
2. Put the OpenBao CA in `bootstrap/bao-ca.pem`. Issue a TLS certificate for
   `agentgateway` from the operator's CA and place the certificate and key in
   `gateway/agentgateway.crt` and `gateway/agentgateway.key`. Put the workload
   issuer's public JWKS in `gateway/jwks.json`. The JWT signing key and all
   administrative credentials stay with the trusted operator.
3. Copy `gateway.example.json` to `gateway/config.json`. Replace the sample
   repository in the route match, URI authorization condition, and upstream
   rewrite. Set the JWT issuer, audience, and subject as appropriate. The sample
   permits only the exact repository metadata GET, requires the authorized
   subject, and strips redirect headers. Its fixed HTTPS backend replaces
   the caller's bearer with an upstream credential.

In OpenBao, configure a KV v2 mount named `secret` and enable AppRole if they
are absent. Create a fine-grained, read-only GitHub credential for that
repository, then store it under `token` at `secret/zenloop/mcp/github-repository`.
Supply a private JSON file containing `{"token": "..."}` through stdin to keep
the value out of command arguments. Run the following from the operator bundle
directory with an authenticated `bao` CLI and `MCP_GATEWAY_PRIVATE` set to the
absolute path of the private staging directory.

```sh
umask 077
bao kv put secret/zenloop/mcp/github-repository - < /private/github-token.json
bao policy write zenloop-mcp-github openbao-policy.hcl
bao write auth/approle/role/zenloop-mcp-github \
  token_policies=zenloop-mcp-github secret_id_num_uses=1 token_period=30m
bao read -field=role_id auth/approle/role/zenloop-mcp-github/role-id \
  > "$MCP_GATEWAY_PRIVATE/bootstrap/role-id"
bao write -f -wrap-ttl=5m -field=wrapping_token auth/approle/role/zenloop-mcp-github/secret-id \
  > "$MCP_GATEWAY_PRIVATE/bootstrap/wrapped-secret-id"
```

Start OpenBao Agent promptly after creating the single-use wrapping token. To
restart the Agent, first provide a fresh wrapping token. Its policy can read
only that credential, and it renders `rendered/github-token` with mode
`0600` and no backups. It periodically checks the KV v2 record for updates.

```sh
export MCP_BAO_ADDR=https://bao.example.com:8200
export MCP_GATEWAY_UID=$(id -u)
export MCP_GATEWAY_GID=$(id -g)
docker compose up -d bao-agent
```

Once the render file is present and nonempty, start the gateway. The Compose
bundle publishes no host ports and disables the gateway administration listener.
The worker can attach only the operator-selected gateway container to the
connector network.

```sh
test -s "$MCP_GATEWAY_PRIVATE/rendered/github-token" &&
  docker compose up -d gateway
docker build -t zenloop-mcp-github:local .
```

## Select a connector from Code

Copy `profiles.example.yaml` into the private configuration directory and
adjust its absolute paths and repository URL. It names the trusted connector
image, its command, the gateway container, the HTTPS URL supplied to the
connector, and the path to a short-lived gateway JWT. Copy the gateway's public
CA to the profile's CA path. Have the workload issuer mint the JWT for the
configured gateway audience and connector subject. Keep the JWT file out of
the checkout with mode `0600`. The approved connector image and Docker
administrators can inspect this delegated JWT.

Code puts the JWT in the connector's `ZENLOOP_MCP_GATEWAY_TOKEN` environment
variable. The manifest specifies the variable name for the upstream URL. If a
custom image requires another token variable, map the token in that trusted
image. Set `ca_file` when the gateway certificate uses a private CA. Code
exposes it via `SSL_CERT_FILE`.

Add a reference to the approved profile in `.zenloop/config.yaml`. This leaves
the image, command, network destination, and credential source in the
operator-owned manifest.

```yaml
mcp:
  servers:
    github:
      connector: github-repository
      description: Read the approved GitHub repository metadata
```

Build the host CLI with `-tags zenloop_mcp` or `-tags zenloop_all`. Then run
Code with both the worker image and the manifest. Gateway-backed connectors use
the same catalog, tool policy, and deferred loading as other Code MCP servers.

```sh
go build -tags zenloop_mcp -o zlc ./code/cmd/zlc
zlc --tool-container zenloop-tool-worker:local \
  --mcp-connectors /absolute/private/path/profiles.yaml \
  -p 'Report the default branch of the approved repository.'
```

Gateway JWTs expire independently of upstream service keys. Before a new scope
or resume, stage a fresh gateway JWT in the approved file. When a JWT expires
during a scope, the gateway refuses subsequent requests. Open a fresh scope to
resume using the connector. Saved sessions retain the selected profile name.
Restarting Code with an updated operator manifest approves the new profile
configuration for that name.

## Rotate an upstream service credential

1. Create a replacement scoped token while the old one is still valid.
2. Update the KV v2 record and wait for OpenBao Agent to render the new value.
   Use KV v2 check-and-set if several operators manage this record.
3. Restart the gateway service to load the replacement and verify a successful
   lookup. Restarting interrupts requests in flight. Reissue failed requests
   only when their operations are safe to repeat.
4. Revoke the old token at the upstream provider.

## Qualify the deployment

The deterministic test runs OpenBao, OpenBao Agent, Agentgateway, and an HTTPS
fixture with synthetic credentials. It checks denial across identities, wrong
audience, expiry, scope boundaries, removed redirect headers, and upstream
authentication before and after rotation.

```sh
ZENLOOP_DOCKER_TESTS=1 python3 -m docs.examples.deployment.mcp_connectors.test_gateway
```

[OpenBao Agent templates](https://openbao.org/docs/agent-and-proxy/agent/template/)
and [Agentgateway file-backed credentials](https://agentgateway.dev/docs/standalone/latest/documentation/configuration/security/backend-authn/key/)
describe the credential handoff.
