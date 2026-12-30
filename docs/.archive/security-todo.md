# Security: future work

ZenLoop delegates whole-process filesystem, network, and environment restrictions to its deployment. Working directories provide path resolution and configuration discovery; file tools accept absolute paths, parent traversal, and external symlinks. Unsandboxed shells inherit the process environment.

Command isolation remains optional and off by default. The core and standard CLI include no concrete adapter; Docker is supplied as a separately imported or explicitly compiled adapter. This sandbox isolates individual commands and scripts. Explicit host-tool bridge calls execute with the ZenLoop process's permissions. ZenLoop does not launch or enforce whole-agent isolation.
See [credential contracts](../public/code/03-reference/02-project/03-provider-credentials.md).

The [tiered isolation architecture](isolation-architecture.md) records proposed
three tool-execution placements: direct, container, and VM/dedicated worker,
with the agent runtime and LLM credentials outside isolated workers. The
[tool call worker architecture](../public/adk/03-reference/03-runtime/12-worker-execution.md) documents the implementation.

The [credential proxy and isolated deployment plan](credential-proxy-plan.md)
records the deployment work; named clients now provide explicit gateway and request authentication,
independent FOSS gateway packaging, and optional OpenShell integration. The Code broker
owns messaging only, not credentials or request proxying. Whole-agent deployment remains
future work.

## Credential boundary

- ZenLoop supports macOS Keychain, Linux Secret Service, environment variables,
  and native-API gateway access. Named clients default to environment credentials
  without keychain fallback; keychain and gateways are explicit. Go callbacks
  support dynamic key retrieval and custom request authentication. YAML supports
  built-in sources only; command helpers are unsupported.
- Proxy connections authenticate with a separate gateway token or explicit
  unauthenticated loopback configuration. Upstream provider keys remain at the
  externally operated gateway.
- Unsandboxed shells inherit the ZenLoop process environment. Environment credentials are visible to those commands; access restrictions belong to the deployment.
- A deployment may keep the trusted provider runtime outside restricted tool
  containers, or use an external model gateway that holds provider keys. ZenLoop's
  shell retains host access unless the host explicitly configures command isolation. See
  [execution isolation and its trusted-workspace contract](../public/code/03-reference/03-tools/03-command-sandboxing.md). Starting another process alone does not enforce isolation.
- OAuth import, additional OS keychains, and native cloud secret-manager SDKs remain
  outside the credential feature.

## Current focus: one ZenLoop process

Each session owns a working-directory pathname and a `workspace.FS` shared by its tools. The directory defaults to the process cwd at construction and can be overridden. File tools and skill discovery/loading accept relative and absolute paths, including parent traversal and external symlinks. There is no harness authorization engine. Developers select tools to control the available capabilities; the deployment controls OS access.

Root agents and subagents in the same process share its OS access restrictions.
Different tool sets can narrow what each model can request. Working directories
are session-owned; different sessions can use different directory roots without
changing the process cwd. An explicitly enabled shell starts in its session
directory but retains host access. Host configuration and transcripts may live
outside the workspace. Goroutines are not separate OS security identities, and
pinning an OS thread does not isolate memory or file descriptors.

## Phase 3: OS isolation and communication between instances

Deferred direction, not a current implementation requirement:

- Support agents requiring different OS-enforced filesystem, network, or other
  access policies by running them in separate ZenLoop instances/processes.
  Each process has one shared OS policy for all of its agents and sessions.
- Explore an explicit launch tool that starts another ZenLoop instance through
  a configured sandbox or launcher. The new instance runs its own agent loop
  and tools. This is a separate possible future deployment direction; the current
  [self-managed tool worker](../public/adk/04-guides/02-deploy-an-adk-tool-worker.md) keeps the agent outside and
  executes tools in workers.
- Select platform backends later: possible options include Linux Landlock,
  namespaces/containers, OS credentials, and supported macOS sandbox mechanisms.
  Starting a process alone does not establish a different access policy. Account
  for inherited restrictions; a more privileged peer requires a launcher outside
  the parent's restricted boundary.
- Explore a greenfield Go version of Bassfish tailored to inter-agent and
  inter-process communication. Existing message contracts and features are not
  compatibility requirements.
- Keep A2A adoption open. It may be useful for interoperability with other agent
  frameworks, while communication solely between ZenLoop instances may use a
  simpler protocol. It is not a required internal protocol at this stage.
- Consider whether the remade Bassfish should become an A2A-centric orchestrator
  for heterogeneous agents. Its role, transport, persistence, delivery semantics,
  and relation to ZenLoop's session lifecycle remain future design questions.

Whole-agent process launchers, Bassfish ports, and A2A integration remain deferred.
The implemented Docker backend isolates command tools only. Future Podman or
native OS backends may reuse the executor and bridge but must enforce the shared
isolation baseline. Platform controls and resource limits are backend-specific;
no alternate backend is currently supported. See the
[documentation-based Podman and App Sandbox assessment](../../sdk/tool/sandbox/README.md#evaluated-alternatives).

Sources reviewed October 30, 2026:

- [Go goroutines FAQ](https://go.dev/doc/faq#goroutines)
- [Go runtime.LockOSThread](https://pkg.go.dev/runtime#LockOSThread)
- [Go Unix process attributes](https://pkg.go.dev/syscall#SysProcAttr)
- [Linux Landlock documentation](https://docs.kernel.org/userspace-api/landlock.html)
- [Apple App Sandbox](https://developer.apple.com/documentation/security/app-sandbox)
- [Apple sandbox inheritance and XPC privilege separation](https://developer.apple.com/library/archive/documentation/Miscellaneous/Reference/EntitlementKeyReference/Chapters/EnablingAppSandbox.html)
