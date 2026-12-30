# Shared provider workload image

The [Agentgateway](../agentgateway/README.md) and [OpenShell](../openshell/README.md)
examples use this image for the report workload, native token counting, and a
typed GitHub metadata tool.

Build from the repository root:

```sh
docker build -f docs/examples/deployment/workload/Dockerfile -t zenloop-deployment-example:demo .
```

Run the local Go tests with
`go test -tags zenloop_anthropic ./docs/examples/deployment/workload`.
