# Structured tools in a container

From the repository root:

```sh
docker build -t zenloop-sandbox:test -f sdk/tool/sandbox/Dockerfile .
go run ./code/examples/sandbox
```

Expected output:

```json
[{"id": 101, "title": "Fix login", "state": "open"}]
```

The example uses a scripted fake model, Python threads, and a local HTTP issue
service. Its synthetic authentication credential stays in the host tool closure.
The container has no network access; the host tool makes the authenticated request.
The output schema is generated from a Go result struct and discovered in Python.
No provider credentials or paid inference are required.

The example explicitly constructs `docker.New(docker.Config{...})` from
`sdk/tool/sandbox/docker` and
passes it to `sandbox.New(Config{Backend: ...})`. Command isolation is off by
default in ordinary SDK/CLI sessions, and Zenloop itself remains in the host
process. Other backend implementations can reuse the executor and tool bridge;
Docker is the only implemented adapter today. The core and standard CLI include
no concrete adapter by default; SDK applications import this adapter without build
tags. To use it in the standard CLI, build with `-tags zenloop_sandbox_docker`
and explicitly select `--sandbox docker`.
