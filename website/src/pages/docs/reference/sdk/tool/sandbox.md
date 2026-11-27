---
layout: ../../../../../layouts/Docs.astro
title: "sdk/tool/sandbox API"
---

# sdk/tool/sandbox API


Import `github.com/tfukaza/zenloop/sdk/tool/sandbox`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/tool/sandbox)

```go
package sandbox // import "github.com/tfukaza/zenloop/sdk/tool/sandbox"

Package sandbox runs Python and shell tools using explicitly configured
isolation backends. Exposed Go tools remain trusted host code and own
credentials.

TYPES

type Backend interface {
	// Start sets the runner's working directory to its view of workspace and returns
	// protocol-only streams. Cancellation must interrupt startup. On error Start
	// returns no process and cleans up partial resources, even after cancellation.
	Start(ctx context.Context, workspace string) (Process, error)
}
    Backend launches fresh isolated runners speaking the protocol documented
    in docs/sandbox-execution.md. Implementations are trusted enforcement code:
    they must separate host credentials, restrict filesystem and network
    access, and reliably stop invocation descendants. Resource controls are
    backend-specific. Backends must support concurrent Start calls and own
    immutable configuration.

type Config struct {
	// MaxPayloadBytes bounds arguments and serialized result content; zero selects 1 MiB.
	MaxPayloadBytes        int
	Backend                Backend
	Tools                  []tool.Tool
	MaxConcurrentToolCalls int
}
    Config is immutable host policy. Exposed tools run in the Zenloop process,
    with its filesystem permissions; script isolation does not restrict host
    calls. Backend is required; zero MaxConcurrentToolCalls selects four host
    calls. The backend remains host-owned and must not change policy during
    execution.

type Executor struct {
	// Has unexported fields.
}
    Executor shares frozen capabilities and bridge permits across all its tools.
    Reuse the same executor across agents and harness reloads. It holds no live
    executions between calls and requires no Close operation.

func New(c Config) (*Executor, error)
    New snapshots host policy without starting processes or contacting a
    backend. There is no default backend: callers must configure isolation
    explicitly.

func (e *Executor) CodeTool() tool.Tool
    CodeTool returns the Python execute_code capability.

func (e *Executor) ShellTool() tool.Tool
    ShellTool returns a shell capability confined to this executor's policy.

func (e *Executor) WithTools(tools []tool.Tool) (*Executor, error)
    WithTools returns an executor with additional tools, sharing backend and
    call permits. Duplicate names fail; the original executor remains unchanged.

type Process interface {
	Stdin() io.WriteCloser
	Stdout() io.ReadCloser
	// Close starts cleanup and waits up to ctx's deadline. Successful cleanup stops
	// descendants, joins owned work, and releases resources. It is idempotent;
	// after a wait timeout cleanup remains owned and bounded. Errors must identify
	// resources requiring recovery without exposing host secrets.
	Close(ctx context.Context) error
}
    Process owns one runner and all resources started by Backend.Start.
    Its nonnil streams must support concurrent Close and blocked I/O;
    closing them unblocks I/O. Canceling the Start context must stop execution.
    The executor closes streams on exit or cancellation, then calls Close after
    joining trusted host calls.
```
