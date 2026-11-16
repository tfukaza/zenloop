package sdk

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
)

// PrepareContextCallback edits the list before each model request.
type PrepareContextCallback func(ctx ModelCallContext) (ContextPreparation, error)

// ContextPreparation contains request-only notices.
type ContextPreparation struct{ SystemNotices []string }

// ModelCallContext supplies the active editing scope and execution identity.
type ModelCallContext struct {
	context.Context
	Agent     *agentctx.Agent
	TaskID    string
	ModelCall int
	Editor    *ContextEditor
}

// BeforeModelCallback inspects the frozen request before generation.
type BeforeModelCallback func(ctx ModelRequestContext) error

// ModelRequestContext identifies a frozen upcoming request.
type ModelRequestContext struct {
	context.Context
	Agent     *agentctx.Agent
	TaskID    string
	ModelCall int
	Request   *PreparedRequest
}

// ContextWindow returns an immutable snapshot of conversation order and payloads.
func (a *Session) ContextWindow() ContextWindow {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.history.snapshot()
}

func (a *Session) editor(ctx context.Context) (*ContextEditor, func()) {
	var accessMu sync.Mutex
	active := true
	editor := newContextEditor(&a.history, func(op func() error) error {
		accessMu.Lock()
		defer accessMu.Unlock()
		if !active {
			return ErrEditorExpired
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		return op()
	})
	editor.notify = a.session.notifyObservers
	if a.transcript != nil {
		editor.record = func(change contextMutation) error {
			record := a.record(change)
			// The editing reservation and accessMu exclude writers during I/O.
			a.mu.Unlock()
			err := a.transcript.write(record)
			a.mu.Lock()
			if err != nil {
				a.failed = true
			}
			return err
		}
	}
	return editor, func() {
		accessMu.Lock()
		defer accessMu.Unlock()
		active = false
		// Escaped editors keep their rejection path, not the agent or context.
		editor.list, editor.record, editor.notify = nil, nil, nil
		a, ctx = nil, nil
	}
}

// EditContext reserves idle editing. It does not roll back successful operations.
func (a *Session) EditContext(ctx context.Context, edit ContextEditCallback) error {
	if ctx == nil || edit == nil {
		return errors.New("context and edit callback are required")
	}
	a.session.mu.Lock()
	a.mu.Lock()
	if a.session.closed || a.session.ctx.Err() != nil {
		a.mu.Unlock()
		a.session.mu.Unlock()
		return ErrSessionClosed
	}
	if a.deleting {
		a.mu.Unlock()
		a.session.mu.Unlock()
		return ErrAgentDeleted
	}
	if a.active != nil || a.editing != nil || a.scheduling {
		a.mu.Unlock()
		a.session.mu.Unlock()
		return ErrBusy
	}
	if a.failed {
		a.mu.Unlock()
		a.session.mu.Unlock()
		return ErrAgentFailed
	}
	done := make(chan struct{})
	a.editing = done
	a.workers.Add(1)
	a.mu.Unlock()
	a.session.mu.Unlock()
	editCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(a.ctx, cancel)
	defer func() {
		defer a.workers.Done()
		stop()
		cancel()
		a.mu.Lock()
		a.editing = nil
		if a.failed {
			a.rejectPending(ErrAgentFailed)
		}
		close(done)
		a.mu.Unlock()
		a.session.signal()
	}()
	editor, expire := a.editor(editCtx)
	err := func() error {
		defer expire()
		return edit(ContextEditContext{Context: editCtx, Agent: a.callbackAgentContext(), Editor: editor})
	}()
	err = errors.Join(err, a.flushTranscript())
	if err != nil {
		return err
	}
	if err := a.session.ctx.Err(); err != nil {
		return err
	}
	if err := editCtx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.history.validate()
}
func (a *Session) prepareContext(ctx context.Context, run *Task, call int, definition *preparedDefinition) (ContextPreparation, error) {
	var out ContextPreparation
	if definition.callbacks.PrepareContext != nil {
		editor, expire := a.editor(ctx)
		var err error
		out, err = func() (ContextPreparation, error) {
			defer expire()
			return definition.callbacks.PrepareContext(ModelCallContext{Context: ctx, Agent: a.agentContext(definition), TaskID: run.id, ModelCall: call, Editor: editor})
		}()
		if err != nil {
			return out, fmt.Errorf("prepare context callback: %w", err)
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return out, a.history.validate()
}
func (a *Session) appendMessage(msg model.Message) error {
	entry := ContextMessage{ID: MessageID(newInternalID()), Message: msg}
	a.mu.Lock()
	if a.transcript != nil {
		record := a.record(contextMutation{Kind: "append", Message: &entry})
		// Task ownership or an idle delivery reservation excludes other mutations.
		a.mu.Unlock()
		err := a.transcript.write(record)
		a.mu.Lock()
		if err != nil {
			a.mu.Unlock()
			return err
		}
	}
	a.history.appendEntry(entry)
	a.mu.Unlock()
	a.session.notifyObservers()
	return nil
}

// Clients returns the invoking agent's immutable provider client registry.
func (c ModelCallContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// Clients returns the invoking agent's immutable provider client registry.
func (c ModelRequestContext) Clients() *model.ClientSet { return c.Agent.Clients() }
