package sdk

import (
	"context"
	"github.com/tfukaza/zenloop/sdk/model"

	"github.com/tfukaza/zenloop/sdk/agentctx"
)

func (a *Session) emitWorkEvent(ctx context.Context, d *preparedDefinition, taskID string, e Event) {
	if len(d.callbacks.OnEvent) == 0 {
		return
	}
	a.eventMu.Lock()
	defer a.eventMu.Unlock()
	for _, hook := range d.callbacks.OnEvent {
		snapshot := e
		snapshot.Metadata = e.Metadata.Clone()
		snapshot.Usage = e.Usage.Clone()
		if e.Delivery != nil {
			delivery := *e.Delivery
			snapshot.Delivery = &delivery
		}
		hook(EventContext{Context: ctx, Agent: a.agentContext(d), TaskID: taskID, Event: snapshot})
	}
}

// EventCallback observes synchronous, serialized diagnostics, not committed-state
// notifications. Context follows the originating task, work, or scheduling operation;
// TaskID may be empty and final events are delivered even after cancellation.
type EventCallback func(ctx EventContext)

// EventContext supplies an owned event payload and its execution identity.
type EventContext struct {
	context.Context
	Agent  *agentctx.Agent
	TaskID string
	Event  Event
}

func (a *Session) callbackAgentContext() *agentctx.Agent {
	return a.agentContext(a.configuration())
}

func (a *Session) agentContext(d *preparedDefinition) *agentctx.Agent {
	return &agentctx.Agent{ClientSet: d.clients, ParentID: a.parentID, BackgroundWork: a.Background(), ID: a.id, Name: d.name, Description: d.description, Parameters: d.parameters, Subagents: subagentInfos(d), Session: &agentctx.Session{ID: a.session.id, WorkingDir: a.session.WorkingDir()}}
}

// ContextEditContext carries the idle editing scope. Its Editor expires when the
// callback returns; its context is canceled by the caller or session shutdown.
type ContextEditContext struct {
	context.Context
	Agent  *agentctx.Agent
	Editor *ContextEditor
}

// Clients returns the invoking agent's immutable provider client registry.
func (c EventContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// Clients returns the invoking agent's immutable provider client registry.
func (c ContextEditContext) Clients() *model.ClientSet { return c.Agent.Clients() }
