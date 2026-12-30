# Deployment examples

| Use case | Example |
| --- | --- |
| Run Code on the host with credentials in the OS keychain | [Local keychain](local_keychain/README.md) |
| Run a repository task in a single container | [Single container](container/README.md) |
| Keep upstream credentials in an independent gateway | [Agentgateway](agentgateway/README.md) |
| Coordinate two Code workloads over an authenticated broker | [Cross-process messaging](cross_process_messaging/README.md) |
| Run Code in an externally managed sandbox | [OpenShell](openshell/README.md) |
| Mediate MCP connector access with Agentgateway and OpenBao | [Gateway-backed MCP connectors](mcp_connectors/README.md) |

The repository-report examples share the [Stock fixture](repository/README.md).
Agentgateway and OpenShell also use a [shared workload image](workload/README.md).
