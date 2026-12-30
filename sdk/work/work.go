// Package work defines shared metadata for retained background operations.
package work

// Lifetime selects the context that owns admitted work.
type Lifetime int

const (
	SessionLifetime Lifetime = iota
	TaskLifetime
)

// Valid reports whether l is a declared lifetime. The zero value is SessionLifetime.
func (l Lifetime) Valid() bool { return l >= SessionLifetime && l <= TaskLifetime }

// Kind identifies a tool invocation or a subagent task.
type Kind string

const (
	ToolKind  Kind = "tool"
	AgentKind Kind = "agent"
)

// Status is the current execution state.
type Status string

const (
	Running     Status = "running"
	Completed   Status = "completed"
	Failed      Status = "failed"
	Canceled    Status = "canceled"
	Interrupted Status = "interrupted"
)

// Info is an independently owned background-work snapshot.
type Info struct {
	ID               string `json:"id"`
	Kind             Kind   `json:"kind"`
	Name             string `json:"name"`
	AgentID          string `json:"agent_id"`
	InvokedByAgentID string `json:"invoked_by_agent_id"`
	OriginTaskID     string `json:"origin_task_id,omitempty"`
	Status           Status `json:"status"`
}

// Handle provides lifecycle control without exposing mutable runtime state.
type Handle interface {
	ID() string
	Done() <-chan struct{}
	Cancel()
	Snapshot() Info
}

// Controller scopes management to work directly invoked by one agent.
type Controller interface {
	List() []Info
	Lookup(string) (Handle, bool)
}
