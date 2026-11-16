---
layout: ../../../../../../layouts/Docs.astro
title: "sdk/tool/sandbox/docker API"
---

# sdk/tool/sandbox/docker API


Import `github.com/tfukaza/zenloop/sdk/tool/sandbox/docker`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/tool/sandbox/docker)

```go
package docker // import "github.com/tfukaza/zenloop/sdk/tool/sandbox/docker"

Package docker provides an explicitly imported local Docker isolation adapter.

TYPES

type Backend struct {
	// Has unexported fields.
}
    Backend starts disposable local containers. Use New to construct it; reuse
    it for concurrent invocations. It keeps no live containers between calls.

func New(c Config) (*Backend, error)
    New snapshots Docker policy without starting processes or daemon I/O.

func (d *Backend) Start(ctx context.Context, workspace string) (process sandbox.Process, err error)
    Start launches the matching zenloop-sandbox runner inside a fresh container.

type Config struct {
	Image       string
	DockerPath  string
	CPUs        int
	MemoryBytes int64
	PIDs        int
}
    Config configures the local Docker backend. Image must already exist
    locally. Zero limits select one CPU, 512 MiB memory, and 64 processes.
```
