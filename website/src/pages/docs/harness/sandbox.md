---
layout: ../../../layouts/Docs.astro
title: "Command execution and sandboxing"
---

# Command execution and sandboxing


Isolation requires an explicitly selected adapter. Compilation of Docker support does not enable it at runtime. Timeouts, background mode, and lifetime are execution policy; they do not by themselves restrict filesystem or networking access. The sandbox guide documents supported guarantees and prerequisites for external isolation.

## Detailed contract and examples

## Command execution isolation

Command isolation is **off by default**. Without host sandbox configuration, the
coding harness runs its selected `bash` on the host; `execute_code` is not enabled.
The SDK and standard CLI include no concrete isolation adapter by default.
Go users explicitly import an adapter and supply it to the shared executor. CLI
users compile the adapter with its build tag and explicitly select it for a session.
No runtime is detected, installed, started, or selected automatically.

Zenloop itself runs in the host process: the agent loop, model client, and exposed
Go tools remain trusted host code. Whole-Zenloop process isolation and launchers
are unimplemented and remain a separate, opt-in future capability.

The shared `sdk/tool/sandbox` package provides backend interfaces, execution
helpers, schemas, and the tool bridge. The separate `sdk/tool/sandbox/docker`
package provides the only implemented adapter today. Importing it does not choose
a default runtime. Its fresh containers share the safe workspace at
`/workspace`; only those files survive between invocations. Other backends may
use a different workspace path. Commands have no direct external network access.

## Run the demo

```sh
docker build -t zenloop-sandbox:test -f containers/sandbox/Dockerfile .
go run ./examples/sandbox
```

The demo uses a fake model and a local authenticated issue service. Python calls
`lookup_issue` concurrently; its credential stays in the host tool closure.
No model credentials, paid inference, or container networking are involved.
See [the complete example](https://github.com/tfukaza/zenloop/blob/main/examples/sandbox/main.go).

For an ordinary model session, explicitly compile and select the Docker adapter:

```sh
go build -tags zenloop_sandbox_docker -o bin/zlc ./code/cli
bin/zlc --client openai --model "$ZENLOOP_MODEL" \
  --cwd /path/to/safe-workspace \
  --sandbox docker --sandbox-image zenloop-sandbox:test \
  --tool execute_code --tool bash \
  --sandbox-tool read --sandbox-tool write \
  --prompt 'Use Python to inspect the workspace files.'
```

The untagged CLI compiles no isolation adapters. `zenloop_all` enables model
providers only; combine it with `zenloop_sandbox_docker` to include Docker too.
`zlc --help` lists the compiled backends. Requesting an uncompiled backend fails
before model binding and explains its adapter build tag. Compiling an adapter
still leaves isolation off until `--sandbox BACKEND` is provided.

`execute_code` requires both explicit tool selection and host sandbox policy.
`--sandbox-tool` exposes only `read`, `write`, `edit`, `search`, and `glob`, and defaults to no
exposed tools. Custom integrations use `sandbox.Config.Tools` in Go. Selecting
sandbox execution replaces every selected harness shell, including file-defined
subagents and background shells. Backend failures never fall back to host commands.
`--shell-env` has been removed. Without sandbox policy, `bash` inherits the Zenloop process environment and permissions. Whole-process access restrictions belong to the deployment. Explicit bridge calls use host-tool permissions and session paths, including outside-directory paths; they do not execute inside the tool container.

Tool catalogs resolve description callbacks from the invoking agent snapshot,
including its current model, before backend startup. The model-facing code-tool
description also renders its catalog per turn. Callback errors prevent startup;
wire catalogs contain resolved data and no callbacks.

## Python tool calls

```python
from concurrent.futures import ThreadPoolExecutor
from zenloop_tools import tools, ToolError

catalog = {entry["name"]: entry for entry in tools.list()}
print(catalog["lookup_issue"]["output_schema"])

try:
    with ThreadPoolExecutor(max_workers=2) as pool:
        issues = list(pool.map(
            lambda id: tools.call("lookup_issue", {"id": id}),
            [101, 102],
        ))
    print([issue["title"] for issue in issues if issue["state"] == "open"])
except ToolError as error:
    print(str(error), error.data)  # Optional structured partial output.
```

Calls are foreground operations. Default host concurrency is four, shared across
all executions using one executor; each invocation admits at most four outstanding
requests, including requests waiting for a host permit. Excess requests fail with
a capacity error. The enclosing execution deadline and shorter per-tool timeouts
apply. Main-script exit, cancellation, and transport failure revoke the bridge,
cancel outstanding host calls, join them, and tear down the isolated execution.
Trusted Go tools must honor cancellation; the host cannot forcibly stop an in-process Go tool.
The outer tool emits normal SDK events; inner calls do not create independent
model transcript entries or SDK tool events.

## Host policy and isolation

Construct a backend explicitly, then create one shared executor:

```go
import (
    "github.com/tfukaza/zenloop/code"
    "github.com/tfukaza/zenloop/sdk/tool"
    "github.com/tfukaza/zenloop/sdk/tool/sandbox"
    "github.com/tfukaza/zenloop/sdk/tool/sandbox/docker"
)

backend, err := docker.New(docker.Config{
    Image: "zenloop-sandbox:test",
})
if err != nil {
    return err
}
executor, err := sandbox.New(sandbox.Config{
    Backend: backend,
    Tools: []tool.Tool{lookupIssue},
})
if err != nil {
    return err
}
cfg := codeyaml.SessionConfig{
    WorkingDir: safeWorkspace,
    Sandbox: executor, // Omit to retain host command execution.
}
```

`New` requires a backend. Both constructors perform no process or daemon I/O;
Docker preflight occurs on first execution. `Config` owns the exposed-tool snapshot
and bridge concurrency limit; `docker.Config` owns image, executable, CPU, memory,
and PID settings. The backend is host-owned, reusable concurrently, and must keep
its policy immutable. The shared package exports no Docker constructors or
settings; Go consumers import `docker` explicitly. Adapter imports need no build
tags in SDK applications; tags control which adapters the standard CLI compiles.

Pass the executor through `codeyaml.SessionConfig.Sandbox`.
Reuse and resupply the same executor for reloads, matching other host overrides;
project YAML cannot modify this policy. The executor owns no persistent executions
and needs no Close method. Lower-level SDK users register its `CodeTool()` and
`ShellTool()` explicitly. Compiled Go tools and definitions remain trusted host code.

Use a **dedicated safe workspace**. Every file there is agent-visible. It must
contain no secrets, service sockets, special files, nested host mounts, or external
sensitive hard links. Keep provider configuration and transcripts outside it.
Filesystem scans cannot enforce this contract against concurrent host changes.
The sandbox is not a filter for secrets already supplied in files or tool results.

Exposed tools must constrain operations and destinations themselves and return safe
data, errors, and diagnostics. An arbitrary credentialed HTTP requester or host
shell would defeat the boundary. Shell, execute_code, agent-management, and
background-management tool names cannot be exposed. Exposed tools must declare
foreground-only scheduling policies. No host work controller or model object is
serialized into the isolated runner.

## Backend contract

`sandbox.Backend.Start(ctx, workspace)` starts a fresh matching runner with its
working directory set to the backend's view of the supplied host workspace. It
returns a `sandbox.Process` with nonnil `Stdin()` and `Stdout()` streams dedicated
to protocol traffic. The executor sends the script and catalog over those streams;
backend startup needs neither provider credentials nor the host-tool registry.

Backend implementations are trusted enforcement code. They must:

- Separate commands from host credentials, credential stores, service/control
  sockets, and host process access that could expose secrets.
- Restrict filesystem access to the dedicated safe workspace, required trusted
  runtime files, and private scratch space. Only workspace files persist.
- Deny direct external networking and stop the runner and its descendants on
  cancellation and completion. A missing protection must fail execution; it must
  never silently downgrade to unrestricted host execution.

Resource limits and platform mechanisms are backend-specific and must be documented
with their limitations. A backend must not claim Docker's CPU, memory, PID,
seccomp, or filesystem implementation unless it actually enforces those controls.
Podman and Apple App Sandbox are future candidates, not supported backends or
compatibility promises. Native OS sandboxes require their own enforcement design;
changing the Docker executable path does not establish support.

`Start` must support concurrent calls and cancellation. A failed start returns no
process and cleans up all partial resources, using a bounded cleanup context that
survives invocation cancellation. For a successful start, canceling its context
stops execution. Stream closure must safely interrupt blocked reads/writes, including
the initial startup frame. `Process.Close(ctx)` is idempotent: it stops descendants,
joins backend-owned work, and releases resources, waiting up to its deadline. It
reports incomplete cleanup and resources requiring recovery with a safe error.
Docker cleanup continues under its own bounded ten-second deadline if a caller
stops waiting early. The shared executor closes streams, cancels and joins host
handlers, then closes the process with a cancellation-independent ten-second
deadline. Valid output and primary errors survive cleanup errors.

### Runner transport

Backends can launch the matching `zenloop-sandbox` runner with isolated stdin/stdout;
they need not parse or implement the protocol. Build the runner from the same
Zenloop revision. There is no cross-version protocol compatibility promise.

For adapter authors, each frame is a four-byte unsigned big-endian JSON payload
length followed by that many UTF-8 JSON bytes. Frames must be nonempty and at most
8 MiB; stdout contains only frames, never diagnostics. The exchange is:

1. Host sends `{"type":"start","mode":"python","source":"...","catalog":[...]}`;
   shell mode uses `"mode":"shell"`. Catalog entries include `parameters` and
   `output_schema`. Empty catalogs may be omitted. Source is at most 1 MiB.
2. Runner sends `{"type":"call","id":1,"name":"lookup","arguments":{...}}`.
   Positive IDs strictly increase per invocation; parallel responses may arrive
   out of order. Arguments and result data are at most 1 MiB each.
3. Host replies `{"type":"result","id":1,"data":{...},"error":{"message":"..."}}`.
   Data/error are omitted when absent. IDs correlate calls, never authorize them.
4. Runner sends `{"type":"exit","output":{"stdout":"...","stderr":"...",
   "exit_code":0,"stdout_truncated":false,"stderr_truncated":false}}`, with an
   optional `error` object. Captured stdout/stderr are each bounded to 64 KiB.

Malformed or replayed frames revoke the invocation. The runner supervises Python
or `bash --noprofile --norc -c` and the invocation-local tool socket; it does not itself enforce OS
isolation. The backend must enforce the boundary before executing the runner.

## Docker backend

The Docker daemon must expose a local Unix socket and support memory/swap, CPU,
PID limits, and seccomp; execution fails preflight otherwise. Images must already
exist locally and include the matching runner protocol. Zenloop resolves an image
to its immutable ID on first use and never pulls implicitly. Use trusted images
without embedded credentials; install dependencies at image build time.

Containers run with no network, a read-only root filesystem, no capabilities,
no new privileges, and the daemon's seccomp profile. Defaults are one CPU,
512 MiB memory with no extra swap, 64 processes, 64 MiB `/tmp`, and bounded stdout
and stderr (64 KiB each). The workspace is the only host bind mount; nested mounts
are disabled. Use the host UID/GID when non-root, otherwise UID/GID 65532. Provision
workspace write permissions explicitly: Zenloop never changes ownership or falls
back to root. Docker client configuration is isolated to prevent inherited proxy
credentials. Docker Desktop's VM may expose dormant tunnel interfaces even with
network disabled; no external route or connectivity is granted.

Docker daemon/kernel compromise, workspace disk quotas, persistence of processes,
remote runtimes, MCP, egress proxies, and host-crash recovery are not covered.
Cleanup failures are reported with the affected container name for host recovery.

## Evaluated alternatives

Documentation review, October 31, 2026. Neither candidate below is implemented or
validated here; no performance comparison has been measured. Neither is selected
as a default. These assessments guide future optional adapters.

| Candidate | Documented behavior | Assessment for Zenloop |
| --- | --- | --- |
| Podman | Daemonless OCI container engine; supports rootless Linux operation. macOS requires a Linux VM. | Promising optional container adapter. It does not remove VM setup on macOS. |
| macOS App Sandbox | Native restrictions configured through signed entitlements and explicit resource grants. | Candidate for a packaged macOS helper; feasibility for arbitrary coding commands remains unproven. |

[Podman's overview](https://docs.podman.io/en/latest/) describes its rootless and
OCI model; [Podman machine](https://docs.podman.io/en/latest/markdown/podman-machine.1.html)
documents the macOS VM requirement. Rootless engine operation is separate from
running a non-root user inside a container. A Podman adapter needs its own Linux
and macOS validation for user mapping, workspace mounts, network denial, resource
controls, and descendant cleanup. Its CLI compatibility does not prove isolation
equivalence. Proxy environment variables are forwarded by default, and some
resource controls are unavailable on rootless cgroups v1 systems; see
[Podman's run contract](https://docs.podman.io/en/latest/markdown/podman-run.1.html).

Apple documents [helper signing and packaging](https://developer.apple.com/documentation/xcode/embedding-a-helper-tool-in-a-sandboxed-app)
and [file access and executable-location restrictions](https://developer.apple.com/documentation/security/accessing-files-from-the-macos-app-sandbox).
An App Sandbox experiment must demonstrate workspace authorization, shell/Python
and arbitrary workspace command execution, separate per-invocation state, network
and credential isolation, and termination of detached descendants. It must not
promise container-style resource limits without implementing them. App Sandbox
is distinct from `sandbox-exec`; Apple's installed `sandbox-exec(1)` manual marks
that command deprecated. No `sandbox-exec` adapter is supplied.

## Structured tool contracts

Every tool definition requires object-valued `Parameters` and `OutputSchema` JSON
schemas. Agents see both in their capability roster; scripts see them in
`tools.list()`. Registry schemas and results are independently owned snapshots.

Define tools as structs with metadata constants with typed `Run` methods and register them directly. Generated adapters derive schemas and handle JSON encoding. JSON tags control names and omission; `description` tags explain fields. Explicit Go schema overrides and runtime hooks are optional. See [tool authoring and generation](/docs/sdk/tool-generation/). Nullable collections retain encoding/json's nil behavior; nil root results are invalid on success.

The low-level `Execute` signature is `(tool.Result, error)`. The `Data` field must contain
a single JSON object conforming to the declared schema. `tool.Text("hello")`
encodes `{"text":"hello"}`; `tool.TextSchema()` declares that convention. Prefer
named fields for results scripts will inspect. Output validation failures discard
invalid data and become tool errors. Panic values and stack traces are not returned.

Provider-facing tool results use a JSON envelope:

```json
{"data":{"text":"hello"},"error":null}
```

A failure can preserve valid partial data:

```json
{"data":{"stdout":"starting\n","stderr":"failed\n","exit_code":7,"stdout_truncated":false,"stderr_truncated":false},"error":{"message":"command exited with code 7"}}
```

Python receives `data` directly, and raises `ToolError` with `.data` on failure.
A background admission receipt carries `work` metadata with null data; the eventual
tool output follows its output schema. `ToolRun.Wait` returns an owned `tool.Result` and the original Go error. Its
`Data` is object JSON; optional ordered `Content` controls model-visible text.
Nil content retains JSON-envelope rendering; explicit empty content suppresses it.
Python `tools.call` returns business data. `tools.call_result` returns both `data`
and `content`; `tools.describe(name)` inspects one permitted definition.

## Validation

Ordinary tests need no Docker daemon or model credentials. Test-only transports
exercise backend independence and the shared protocol without claiming isolation.
Python 3 enables local runner tests. Linux CI builds the image and requires real Docker isolation tests.
To run those on Docker Desktop or Linux:

```sh
ZENLOOP_DOCKER_TESTS=1 go test -race ./sdk/tool/sandbox/docker -count=1
go test -tags zenloop_sandbox_docker ./code/cli -run 'TestCLI(Sandbox|ExplicitDocker|DockerHelp)' -count=1
```

Set `ZENLOOP_SANDBOX_IMAGE` to use another prebuilt compatible image.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/tool/sandbox/).


## Continue reading

- [Run your first coding task](/docs/harness/first-task/)
- [Embed the coding harness in Go](/docs/harness/embedding/)
- [Configuration and the .agent layout](/docs/harness/configuration/)
- [Built-in coding tools](/docs/harness/tools/)
- [Reloading and live configuration](/docs/harness/reload/)
- [CLI command reference](/docs/harness/cli/)
- [Credentials and deployment](/docs/harness/deployment/)
- [Harness API index and troubleshooting](/docs/harness/api/)

