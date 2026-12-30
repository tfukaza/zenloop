# Team workload image

This Go program participates in the
[cross-process messaging demo](../README.md). The runner supplies the broker,
model gateway, workspace, and artifact configuration for each workload.

Build the image from the repository root:

```sh
docker build -f docs/examples/deployment/cross_process_messaging/team/Dockerfile -t zenloop-team:demo .
```
