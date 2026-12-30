# Command sandbox backends

The [executor](sandbox.go) runs Python and shell tools using a backend selected
by the host. The [Docker backend](docker/) implements this contract.
See [command sandboxing](../../../docs/public/code/03-reference/03-tools/03-command-sandboxing.md)
for configuration and execution boundaries.

## Evaluated alternatives

Documentation review, October 31, 2026. Neither candidate below is implemented or
validated here; no performance comparison has been measured. Neither is selected
as a default. These assessments guide future optional adapters.

| Candidate | Documented behavior | Assessment for ZenLoop |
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
