---
layout: ../../../../layouts/Docs.astro
title: "sdk/agentctx API"
---

# sdk/agentctx API


Import `github.com/tfukaza/zenloop/sdk/agentctx`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/agentctx)

```go
package agentctx // import "github.com/tfukaza/zenloop/sdk/agentctx"

Package agentctx defines owned agent and session metadata shared by tools and
callbacks.

TYPES

type Agent struct {
	// ClientSet is shared immutable routing configuration, excluded from metadata.
	ClientSet *model.ClientSet `json:"-"`

	ParentID       string
	BackgroundWork []work.Info
	ID             string
	Name           string
	Description    string
	Parameters     AgentParameters
	Subagents      []SubagentInfo
	Session        *Session
}
    Agent is an owned metadata snapshot. Changing its fields does not
    reconfigure the runtime agent. The model implementation in Parameters
    remains shared.

func (a *Agent) Clients() *model.ClientSet
    Clients returns the invoking agent's immutable client registry.

func (a *Agent) Clone() *Agent
    Clone returns an independently owned snapshot. The model implementation
    remains shared and must permit concurrent use. A nil receiver returns nil.

type AgentParameters struct {
	// DeleteOnTaskEnd removes the agent and its descendants after any terminal outcome.
	Images             bool
	DeleteOnTaskEnd    bool
	SubagentLifetime   work.Lifetime
	Model              model.Model
	SystemPrompt       string
	MaxModelCalls      int
	MaxConcurrentTools int
	ModelTimeout       time.Duration
	ToolTimeout        time.Duration
}
    AgentParameters supplies execution settings. Zero limits select defaults.
    A copied value shares the model implementation, which must permit concurrent
    use. Runtime updates are applied at model-turn boundaries.

type Session struct {
	ID         string
	WorkingDir string
}
    Session is an independently owned snapshot, not a session management handle.

type SubagentInfo struct {
	Name        string
	Description string
}
    SubagentInfo describes an available definition, not a running agent
    instance. It contains only direct-child metadata and never expands a
    recursive graph.
```
