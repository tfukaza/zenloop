---
layout: ../../../../layouts/Docs.astro
title: "sdk/work API"
---

# sdk/work API


Import `github.com/tfukaza/zenloop/sdk/work`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/work)

```go
package work // import "github.com/tfukaza/zenloop/sdk/work"

Package work defines shared metadata for retained background operations.

TYPES

type Controller interface {
	List() []Info
	Lookup(string) (Handle, bool)
}
    Controller scopes management to work directly invoked by one agent.

type Handle interface {
	ID() string
	Done() <-chan struct{}
	Cancel()
	Snapshot() Info
}
    Handle provides lifecycle control without exposing mutable runtime state.

type Info struct {
	ID               string `json:"id"`
	Kind             Kind   `json:"kind"`
	Name             string `json:"name"`
	AgentID          string `json:"agent_id"`
	InvokedByAgentID string `json:"invoked_by_agent_id"`
	OriginTaskID     string `json:"origin_task_id,omitempty"`
	Status           Status `json:"status"`
}
    Info is an independently owned background-work snapshot.

type Kind string
    Kind identifies a tool invocation or a subagent task.

const (
	ToolKind  Kind = "tool"
	AgentKind Kind = "agent"
)
type Lifetime int
    Lifetime selects the context that owns admitted work.

const (
	SessionLifetime Lifetime = iota
	TaskLifetime
)
type Status string
    Status is the current execution state.

const (
	Running   Status = "running"
	Completed Status = "completed"
	Failed    Status = "failed"
	Canceled  Status = "canceled"
)
```
