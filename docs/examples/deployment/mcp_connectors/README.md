# Gateway-backed MCP connectors

This operator bundle runs a connector behind a gateway with credentials held in
OpenBao. The [configuration guide](../../../public/code/04-guides/02-gateway-backed-connectors.md)
explains the example configuration, service boundaries, and qualification.

From the repository root, run the synthetic Docker integration after preparing
the images in the guide:

```sh
ZENLOOP_DOCKER_TESTS=1 python3 -m docs.examples.deployment.mcp_connectors.test_gateway
```
