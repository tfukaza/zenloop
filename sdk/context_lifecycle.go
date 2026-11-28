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
// For a hibernated agent, use ReadContextWindow to handle storage errors.
func (a *Session) ContextWindow() ContextWindow {
	window, err := a.ReadContextWindow(context.WithoutCancel(a.ctx))
	if err != nil && a.session.logger != nil {
		a.session.logger.Error("reading hibernated context", "agent", a.id, "error", err)
	}
	return window
}

// ReadContextWindow inspects working history without changing agent residency.
func (a *Session) ReadContextWindow(ctx context.Context) (ContextWindow, error) {
	if ctx == nil {
		return ContextWindow{}, errNilContext
	}
	a.mu.Lock()
	if !a.sleeping {
		snapshot := a.history.snapshot()
		a.mu.Unlock()
		return snapshot, nil
	}
	a.mu.Unlock()
	history, err := a.readHibernated(ctx)
	if err != nil {
		return ContextWindow{}, err
	}
	return history.snapshot(), nil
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
	if a.session.checkpoint != nil {
		editor.checkpoint = func() error {
			if a.history.validate() != nil {
				return nil
			}
			messages := make([]CheckpointMessage, 0, len(a.history.nodes))
			for n := a.history.head; n != nil; n = n.next {
				messages = append(messages, CheckpointMessage(n.value))
			}
			return a.session.commitCheckpoint(Checkpoint{Context: &ContextCheckpoint{AgentID: a.id, Replace: true, Messages: messages}})
		}
	}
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
		editor.list, editor.record, editor.notify, editor.checkpoint = nil, nil, nil, nil
		a, ctx = nil, nil
	}
}

// EditContext reserves idle editing. It does not roll back successful operations.
func (a *Session) EditContext(ctx context.Context, edit ContextEditCallback) error {
	if ctx == nil || edit == nil {
		return errors.New("context and edit callback are required")
	}
	if err := a.wake(ctx); err != nil {
		return err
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
	if a.sleeping || a.active != nil || a.editing != nil || a.scheduling {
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
	return a.commitTransition(msg, nil, nil)
}

// commitTransition writes the complete recoverable change before publishing it.
func (a *Session) commitTransition(msg model.Message, operation *OperationCheckpoint, next *preparedDefinition) error {
	hasMessage := msg.Role() != ""
	var entry ContextMessage
	if hasMessage {
		entry = ContextMessage{ID: MessageID(newInternalID()), Message: msg}
	}
	a.mu.Lock()
	if hasMessage && a.transcript != nil {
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
	if a.session.checkpoint != nil {
		record, err := a.transitionLocked(entry, operation, next)
		if err == nil && record != nil {
			err = a.session.commitCheckpoint(*record)
		}
		if err != nil {
			a.mu.Unlock()
			return err
		}
	}
	if hasMessage {
		a.history.appendEntry(entry)
	}
	if next != nil {
		a.session.reserveDefinitionPaths(next)
		a.reconcileDeferredLocked(next)
		a.preparedDefinition = next
	}
	a.mu.Unlock()
	a.session.notifyObservers()
	return nil
}

// Clients returns the invoking agent's immutable provider client registry.
func (c ModelCallContext) Clients() *model.ClientSet { return c.Agent.Clients() }

// Clients returns the invoking agent's immutable provider client registry.
func (c ModelRequestContext) Clients() *model.ClientSet { return c.Agent.Clients() }
