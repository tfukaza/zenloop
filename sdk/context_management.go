package sdk

import (
	"context"
	"fmt"
	"sync"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

// ManageContextCallback edits history after request composition and before BeforeModel.
type ManageContextCallback func(ContextManagementContext) error

// ModelObservation describes the last successful primary call with its frozen request.
type ModelObservation struct {
	Model        model.Model
	Request      *PreparedRequest
	OutputTokens int64
}

// ContextManagementContext supplies immutable views and a scoped editor.
// Window contains retained history; RequestOnlyMessages follows it in Request.
type ContextManagementContext struct {
	context.Context
	Agent               *agentctx.Agent
	TaskID              string
	ModelCall           int
	Request             *PreparedRequest
	Window              ContextWindow
	Editor              *ContextEditor
	RequestOnlyMessages model.List[model.Message]
	Previous            *ModelObservation
	recordUsage         func(model.Usage) error
}

// RecordUsage adds auxiliary usage and expires when the callback returns.
func (c ContextManagementContext) RecordUsage(usage model.Usage) error {
	if c.recordUsage == nil {
		return ErrEditorExpired
	}
	return c.recordUsage(usage)
}
func (a *Session) manageContext(ctx context.Context, task *Task, call int, d *preparedDefinition, request *PreparedRequest, usage *model.Usage) (*PreparedRequest, error) {
	if d.callbacks.ManageContext == nil {
		return request, nil
	}
	editor, expire := a.editor(ctx)
	defer expire()
	var mu sync.Mutex
	active := true
	var extra model.Usage
	record := func(u model.Usage) error {
		mu.Lock()
		defer mu.Unlock()
		if !active {
			return ErrEditorExpired
		}
		extra.Add(u)
		return nil
	}
	defer func() { mu.Lock(); active = false; usage.Add(extra); mu.Unlock() }()
	a.mu.Lock()
	var previous *ModelObservation
	if a.observation != nil {
		copy := *a.observation
		previous = &copy
	}
	a.mu.Unlock()
	notices := request.request.RequestOnlyMessages()
	c := ContextManagementContext{Context: ctx, Agent: a.agentContext(d), TaskID: task.id, ModelCall: call, Request: request, Window: a.ContextWindow(), RequestOnlyMessages: notices, Previous: previous, recordUsage: record, Editor: editor}
	if err := d.callbacks.ManageContext(c); err != nil {
		return nil, fmt.Errorf("manage context callback: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var changed bool
	if err := editor.apply(func() error { changed = editor.changed; return nil }); err != nil {
		return nil, err
	}
	if !changed {
		return request, nil
	}
	a.mu.Lock()
	err := a.history.validate()
	a.mu.Unlock()
	if err != nil {
		return nil, err
	}
	next := request.request.Input()
	next.Messages = a.requestHistory()
	return &PreparedRequest{model: request.model, request: model.NewRequest(next)}, nil
}

// Clients returns the invoking agent's immutable provider client registry.
func (c ContextManagementContext) Clients() *model.ClientSet { return c.Agent.Clients() }
