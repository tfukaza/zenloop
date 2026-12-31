package sdk

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"time"

	"github.com/tfukaza/zenloop/sdk/internal/identity"
	"github.com/tfukaza/zenloop/sdk/internal/transcript"
	"github.com/tfukaza/zenloop/sdk/model"
)

// agentConversation owns retained history and its in-memory residency.
type agentConversation struct {
	history      messageList
	transcript   *transcript.Log
	observation  *ModelObservation
	idleSince    time.Time
	sleeping     bool
	waking       *wakeAttempt
	residencyErr error
}

// History returns an immutable snapshot of the current working conversation.
func (a *Session) History() model.List[model.Message] {
	a.mu.Lock()
	if !a.conversation.sleeping {
		messages := a.conversation.history.messages()
		a.mu.Unlock()
		return model.NewList(messages)
	}
	a.mu.Unlock()
	window := a.ContextWindow()
	messages := make([]model.Message, 0, len(window.messages))
	for _, entry := range window.messages {
		messages = append(messages, entry.Message)
	}
	return model.NewList(messages)
}

func (a *Session) requestHistory() []model.Message {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conversation.history.messages()
}

// ContextWindow returns an immutable snapshot of conversation order and payloads.
// For a hibernated agent, use ReadContextWindow to handle storage errors.
func (a *Session) ContextWindow() ContextWindow {
	window, err := a.ReadContextWindow(context.WithoutCancel(a.lifecycle.Context))
	if err != nil && a.runtime.logger != nil {
		a.runtime.logger.Error("reading hibernated context", "agent", a.id, "error", err)
	}
	return window
}

// ReadContextWindow inspects working history without changing agent residency.
func (a *Session) ReadContextWindow(ctx context.Context) (ContextWindow, error) {
	if ctx == nil {
		return ContextWindow{}, errNilContext
	}
	a.mu.Lock()
	if !a.conversation.sleeping {
		snapshot := a.conversation.history.snapshot()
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

// EditContext reserves idle editing. It does not roll back successful operations.
func (a *Session) EditContext(ctx context.Context, edit ContextEditCallback) error {
	if ctx == nil || edit == nil {
		return errors.New("context and edit callback are required")
	}
	if err := a.wake(ctx); err != nil {
		return a.admissionError(err, sessionFirst)
	}
	a.runtime.mu.Lock()
	a.mu.Lock()
	if err := a.idleAdmissionErrorLocked(idleAdmission{order: sessionFirst, action: actionEdit, conversation: true}); err != nil {
		a.mu.Unlock()
		a.runtime.mu.Unlock()
		return err
	}
	a.beginExclusiveLocked(AgentEditingContext)
	a.startActivityLocked(AgentActivityEditingContext)
	a.lifecycle.InFlight.Add(1)
	a.mu.Unlock()
	a.runtime.mu.Unlock()
	editCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(a.lifecycle.Context, cancel)
	defer func() {
		defer a.lifecycle.InFlight.Done()
		stop()
		cancel()
		a.mu.Lock()
		a.finishExclusiveLocked(AgentEditingContext)
		a.finishActivityLocked(AgentActivityEditingContext)
		if a.state == AgentFailed {
			a.rejectPending(ErrAgentFailed)
		}
		a.mu.Unlock()
		a.runtime.signal()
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
	if err := a.runtime.ctx.Err(); err != nil {
		return err
	}
	if err := editCtx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conversation.history.validate()
}

func (a *Session) editor(ctx context.Context) (*ContextEditor, func()) {
	var accessMu sync.Mutex
	active := true
	editor := newContextEditor(&a.conversation.history, func(op func() error) error {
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
	editor.notify = a.runtime.notifyObservers
	if a.runtime.checkpoint != nil {
		editor.checkpoint = func() error {
			if a.conversation.history.validate() != nil {
				return nil
			}
			messages := make([]CheckpointMessage, 0, len(a.conversation.history.nodes))
			for n := a.conversation.history.head; n != nil; n = n.next {
				messages = append(messages, CheckpointMessage(n.value))
			}
			return a.runtime.commitCheckpoint(Checkpoint{Context: &ContextCheckpoint{AgentID: a.id, Replace: true, Messages: messages}})
		}
	}
	if a.conversation.transcript != nil {
		editor.record = func(change contextMutation) error {
			record := a.record(change)
			// The editing reservation and accessMu exclude writers during I/O.
			a.mu.Unlock()
			err := a.conversation.transcript.Write(record)
			a.mu.Lock()
			if err != nil {
				a.failLocked()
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

func (a *Session) appendMessage(msg model.Message) error {
	return a.commitTransition(ContextMessage{Message: msg}, nil)
}

// commitTransition writes the complete recoverable change before publishing it.
func (a *Session) commitTransition(entry ContextMessage, operation *OperationCheckpoint) error {
	hasMessage := entry.Message.Role() != ""
	if hasMessage && entry.ID == "" {
		entry.ID = MessageID(identity.Opaque())
	}
	a.mu.Lock()
	if hasMessage && a.conversation.transcript != nil {
		record := a.record(contextMutation{Kind: "append", Message: &entry})
		// Task ownership or an idle delivery reservation excludes other mutations.
		a.mu.Unlock()
		err := a.conversation.transcript.Write(record)
		a.mu.Lock()
		if err != nil {
			a.mu.Unlock()
			return err
		}
	}
	if a.runtime.checkpoint != nil {
		record, err := a.transitionLocked(entry, operation)
		if err == nil && record != nil {
			err = a.runtime.commitCheckpoint(*record)
		}
		if err != nil {
			a.mu.Unlock()
			return err
		}
	}
	if hasMessage {
		a.conversation.history.appendEntry(entry)
	}
	a.mu.Unlock()
	a.runtime.notifyObservers()
	return nil
}

// contextMutation records only new messages or the IDs affected by a structural edit.
type contextMutation struct {
	Kind       string           `json:"kind"`
	Message    *ContextMessage  `json:"message,omitempty"`
	MessageIDs []MessageID      `json:"message_ids,omitempty"`
	Before     MessageID        `json:"before,omitempty"`
	Messages   []ContextMessage `json:"messages,omitempty"`
}

type transcriptRecord struct {
	Version   int    `json:"version"`
	SessionID string `json:"session_id"`
	AgentID   string `json:"agent_id"`
	contextMutation
	ModelCall int               `json:"model_call,omitempty"`
	Count     *model.TokenCount `json:"count,omitempty"`
}

func (a *Session) openTranscript(dir string) error {
	if dir == "" {
		return nil
	}
	log, err := transcript.Open(filepath.Join(dir, a.runtime.id, a.id+".jsonl"))
	if err != nil {
		return err
	}
	a.conversation.transcript = log
	if err := a.conversation.transcript.Write(a.record(contextMutation{Kind: "created"})); err != nil {
		_ = a.closeTranscript()
		return err
	}
	if len(a.conversation.history.nodes) != 0 {
		snapshot := a.conversation.history.snapshot()
		if err := a.conversation.transcript.Write(a.record(contextMutation{Kind: "replace", Messages: snapshot.messages})); err != nil {
			_ = a.closeTranscript()
			return err
		}
	}
	if err := a.conversation.transcript.Flush(); err != nil {
		_ = a.closeTranscript()
		return err
	}
	return nil
}

// record captures identity while the working state is locked or not yet published.
func (a *Session) record(change contextMutation) transcriptRecord {
	record := transcriptRecord{Version: 1, SessionID: a.runtime.id, AgentID: a.id, contextMutation: change}
	return record
}

// logTokenCount writes request metadata without retaining its messages or notices.
func (a *Session) logTokenCount(call int, count model.TokenCount) error {
	a.mu.Lock()
	log := a.conversation.transcript
	record := a.record(contextMutation{Kind: "token_count"})
	a.mu.Unlock()
	if log == nil {
		return nil
	}
	record.ModelCall, record.Count = call, &count
	return log.Write(record)
}

func (a *Session) flushTranscript() error {
	if a.conversation.transcript == nil {
		return nil
	}
	err := a.conversation.transcript.Flush()
	if err != nil {
		a.mu.Lock()
		a.failLocked()
		a.rejectPending(ErrAgentFailed)
		a.mu.Unlock()
	}
	return err
}

// closeTranscript runs only after the session has joined its task and editing work.
func (a *Session) closeTranscript() error {
	return a.conversation.transcript.Close()
}
