---
slug: harness/architecture/mcp-connectors
---

# MCP connectors

The placement of a Model Context Protocol (MCP) server determines which files, credentials, and network destinations it can reach. The same agent capability policy applies in every placement.

## Local MCP

With host tools, the MCP client runs in Code. It can start a local server over standard I/O or connect to an external server over HTTP. A local server launched by the Code CLI uses the host account's permissions and inherits the Code process environment with any server-specific variables applied on top.

In a managed tool container, the worker starts local MCP servers and talks to them over standard I/O. These servers inherit the container environment plus any server-specific variables. They share the writable project mount and lack external network access.

## Remote MCP

Code can connect to a Streamable HTTP endpoint from the host. It authenticates, lists the tools, and runs calls on the selected server. An MCP gateway can serve as that endpoint and keep upstream credentials on the gateway. See [MCP configuration](../../03-reference/03-tools/02-mcp-configuration.md) for credential setup and exposure.

An agent in host mode can also delegate a remote MCP connection to a supported model provider. The provider receives the endpoint and its credential, then lists and executes the tools. If Code owns the connection, it can still delegate tool search while keeping execution and authentication on the host.

## Gateway-backed MCP

In managed container mode, Code can start a separate connector container for an MCP server that needs an external service. Code exchanges MCP calls with the connector over standard I/O. The connector has no checkout mount and its only network peer is the approved gateway container.

```mermaid
flowchart TD
accDescr: Code talks to a separate MCP connector over standard I/O. The connector authenticates to the gateway over HTTPS. The gateway applies its route policy and uses its upstream credential to reach the service.
    Code[Code host] -->|MCP over standard I/O| Connector[Connector container]
    Connector -->|HTTPS with delegated token| Gateway[Gateway]
    Gateway -->|Approved request with upstream key| Service[External service]
```

The connector receives a delegated gateway token. The gateway enforces its route policy and supplies the upstream service credential. For example, a connector can be granted read access to metadata for one repository while the coding worker stays offline. The project chooses an approved profile. The operator controls its image, command, gateway destination, and token source.

[Deploy a gateway-backed MCP connector](../../04-guides/02-gateway-backed-connectors.md)
