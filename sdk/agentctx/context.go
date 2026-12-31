// Package agentctx defines owned agent and session metadata shared by tools and callbacks.
package agentctx

import (
	"slices"
	"time"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/work"
)

// RunEndAction selects what happens to a session after its run finishes.
type RunEndAction string

const (
	RunEndIdle   RunEndAction = "idle"
	RunEndClose  RunEndAction = "close"
	RunEndDelete RunEndAction = "delete"
)

func (a RunEndAction) Valid() bool {
	return a == RunEndIdle || a == RunEndClose || a == RunEndDelete
}

// AgentParameters supplies execution settings. Zero limits select defaults.
// A copied value shares the model implementation, which must permit concurrent use.
// Runtime updates are applied at model-turn boundaries.
type AgentParameters struct {
	Images bool
	// ResumeOnChildReply allows a child's answer to start a new run on an idle
	// agent that has already run. Nil enables automatic resumption.
	ResumeOnChildReply *bool
	// RunEnd defaults to idle. Close and delete run after any final answer is recorded by the parent.
	RunEnd           RunEndAction
	SubagentLifetime work.Lifetime
	Model            model.Model
	SystemPrompt     string
	// SystemPromptSections selects the catalog sections to seed at startup.
	SystemPromptSections []string
	MaxModelCalls        int
	MaxConcurrentTools   int
	ModelTimeout         time.Duration
	ToolTimeout          time.Duration
}

// Clone copies mutable settings.
func (p AgentParameters) Clone() AgentParameters {
	if p.ResumeOnChildReply != nil {
		p.ResumeOnChildReply = new(*p.ResumeOnChildReply)
	}
	p.SystemPromptSections = slices.Clone(p.SystemPromptSections)
	return p
}

// Session is an independently owned snapshot, not a session management handle.
type Session struct {
	ID         string
	WorkingDir string
}

// SubagentInfo describes an available definition, not a running agent instance.
// It contains only direct-child metadata and never expands a recursive graph.
type SubagentInfo struct {
	Name        string
	Description string
}

// Agent is an owned metadata snapshot. Changing its fields does not reconfigure
// the runtime agent. The model implementation in Parameters remains shared.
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

// Clone returns an independently owned snapshot. The model implementation remains
// shared and must permit concurrent use. A nil receiver returns nil.
func (a *Agent) Clone() *Agent {
	if a == nil {
		return nil
	}
	v := *a
	v.Parameters = a.Parameters.Clone()
	v.BackgroundWork = slices.Clone(a.BackgroundWork)
	v.Subagents = slices.Clone(a.Subagents)
	if a.Session != nil {
		s := *a.Session
		v.Session = &s
	}
	return &v
}

// Clients returns the invoking agent's immutable client registry.
func (a *Agent) Clients() *model.ClientSet {
	if a == nil {
		return nil
	}
	return a.ClientSet
}
