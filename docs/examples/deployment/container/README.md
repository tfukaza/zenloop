# Code in a single container

The runner supplies an Anthropic key at runtime and executes Code against a
writable copy of the [Stock repository](../repository/README.md). The
[container deployment guide](../../../public/code/04-guides/04-deployment/02-container-deployment.md)
covers the image, artifact mounts, and live execution.

From the repository root, run the offline runner checks:

```sh
python3 -m unittest -v docs.examples.deployment.container.test_container_demo
```

For the Docker qualification, build the image and set `ZENLOOP_DOCKER_TESTS=1`
and `ZENLOOP_CODE_IMAGE`. The fixture tests use a synthetic upstream.
