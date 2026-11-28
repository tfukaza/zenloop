package sdk

import (
	"context"
	"errors"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
)

// BackgroundCompletion identifies retained work and its eventual output. Producers
// retain the result if Submit fails; admitting a notification does not own the work.
type BackgroundCompletion struct {
	Kind string
	ID   string
	Text string
}

// Operation supplies exactly one payload. Messages default to urgent; updates
// default to urgent. Urgent updates apply between complete turns. Completions
// always remain normal and wait for a completion boundary.
type Operation struct {
	reload     *reloadRequest
	Input      *UserMessage
	Message    *string
	Update     *AgentUpdate
	Completion *BackgroundCompletion
	Urgency    messaging.Urgency
	// NotifyOnError adds request-only feedback if an admitted update is rejected
	// at application. It is valid only with Update; the handle still reports error.
	NotifyOnError bool
	// Checkpoint durably records each admission and disposition of a user message
	// when the session has a checkpoint sink.
	Checkpoint bool
}

// OperationID identifies an admitted operation independently of history messages.
type OperationID string

// ID returns the stable admission identity.
func (h *OperationHandle) ID() OperationID { return h.id }

// OperationHandle resolves when an operation is applied, independently of model
// success. Wait contexts affect waiting only. Callbacks must not wait on queued work.
type OperationHandle struct {
	id       OperationID
	done     chan struct{}
	deferred bool
	task     *Task
	err      error
}

func (h *OperationHandle) Done() <-chan struct{} { return h.done }
func (h *OperationHandle) Wait(ctx context.Context) (*Task, error) {
	select {
	case <-h.done:
	default:
		select {
		case <-h.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return h.task, h.err
}
func (h *OperationHandle) finish(task *Task, err error) {
	h.task, h.err = task, err
	if !h.deferred {
		close(h.done)
	}
}

type pendingOperation struct {
	operation Operation
	handle    *OperationHandle
	bytes     int
}

// QueueLimits bounds pending operations and each boundary batch. Zero fields use
// defaults: 256 pending operations, 4 MiB content, and 32 operations per batch.
// Bytes count message/completion text; configuration graphs retain their normal
// validation and ownership contracts and are bounded by operation count only.
type QueueLimits struct {
	MaxPending int
	MaxBytes   int
	BatchSize  int
}

func (l QueueLimits) resolve() (QueueLimits, error) {
	if l.MaxPending == 0 {
		l.MaxPending = 256
	}
	if l.MaxBytes == 0 {
		l.MaxBytes = 4 << 20
	}
	if l.BatchSize == 0 {
		l.BatchSize = 32
	}
	if l.MaxPending < 1 || l.MaxBytes < 1 || l.BatchSize < 1 {
		return l, errors.New("operation queue limits must be positive")
	}
	return l, nil
}

// Submit admits owned work without waiting for an eligible boundary. Admission
// context cancellation does not retract accepted work. Overflow returns ErrFull.
// Stopped agents accept configuration without resuming; other work returns
// ErrAgentStopped until an explicit Start.
func (a *Session) Submit(ctx context.Context, op Operation) (*OperationHandle, error) {
	if err := a.checkDeleted(); err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, &ConfigError{errNilContext}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	n := 0
	if op.reload != nil {
		n++
	}
	if op.Input != nil {
		n++
	}
	if op.Message != nil {
		n++
	}
	if op.Update != nil {
		n++
	}
	if op.Completion != nil {
		n++
	}
	if n != 1 || op.Urgency > messaging.Normal {
		return nil, &ConfigError{errors.New("exactly one operation payload and a valid urgency are required")}
	}
	if op.Checkpoint && op.Input == nil && op.Message == nil {
		return nil, &ConfigError{errors.New("only user messages can request an admission checkpoint")}
	}
	if op.NotifyOnError && op.Update == nil && op.reload == nil {
		return nil, &ConfigError{errors.New("NotifyOnError requires an update")}
	}
	bytes := 0
	if op.Input != nil {
		v, n, err := op.Input.freeze()
		if err != nil {
			return nil, &ConfigError{Err: err}
		}
		op.Input = &v
		bytes = n
	}
	if op.Message != nil {
		v := *op.Message
		op.Message = &v
		bytes = len(v)
	}
	if op.Update != nil {
		v, err := snapshotUpdate(ctx, *op.Update, a.Parameters())
		if err != nil {
			return nil, &ConfigError{err}
		}
		op.Update = &v
		if op.Urgency == messaging.Unspecified {
			op.Urgency = messaging.Urgent
		}
	}
	if op.Completion != nil {
		v := *op.Completion
		op.Completion = &v
		bytes = len(v.Text) + len(v.ID) + len(v.Kind)
		op.Urgency = messaging.Normal
	}
	if op.Urgency == messaging.Unspecified {
		op.Urgency = messaging.Urgent
	}
	a.session.mu.Lock()
	defer a.session.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.session.closed || a.session.ctx.Err() != nil || a.closed || a.ctx.Err() != nil {
		return nil, ErrSessionClosed
	}
	if a.deleting {
		return nil, ErrAgentDeleted
	}
	if a.failed {
		return nil, ErrAgentFailed
	}
	if a.parentID != "" && !a.started && op.Update == nil && op.reload == nil {
		return nil, ErrNotStarted
	}
	if a.suppressResume && op.Update == nil && op.reload == nil {
		return nil, ErrAgentStopped
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(a.pending) >= a.session.limits.MaxPending || bytes > a.session.limits.MaxBytes-a.pendingBytes {
		return nil, messaging.ErrFull
	}
	h := &OperationHandle{id: OperationID(newInternalID()), done: make(chan struct{})}
	pending := pendingOperation{op, h, bytes}
	if err := a.session.commitOperation(a.id, pending, "", "pending", nil); err != nil {
		return nil, err
	}
	a.pending = append(a.pending, pending)
	a.pendingBytes += bytes
	a.session.signal()
	return h, nil
}

func (a *Session) takeOperations(all bool) []pendingOperation {
	defer a.session.notifyObservers()
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.takeOperationsLocked(all)
}

func (a *Session) takeOperationsLocked(all bool) []pendingOperation {
	var batch []pendingOperation
	for _, urgency := range []messaging.Urgency{messaging.Urgent, messaging.Normal} {
		if urgency == messaging.Normal && !all {
			break
		}
		for _, p := range a.pending {
			if p.operation.Urgency == urgency && len(batch) < a.session.limits.BatchSize {
				batch = append(batch, p)
			}
		}
	}
	if len(batch) == 0 {
		return nil
	}
	urgent, normal := 0, 0
	for _, p := range batch {
		if p.operation.Urgency == messaging.Urgent {
			urgent++
		} else {
			normal++
		}
		a.pendingBytes -= p.bytes
	}
	rest := a.pending[:0]
	for _, p := range a.pending {
		if p.operation.Urgency == messaging.Urgent && urgent > 0 {
			urgent--
		} else if p.operation.Urgency == messaging.Normal && normal > 0 {
			normal--
		} else {
			rest = append(rest, p)
		}
	}
	clear(a.pending[len(rest):])
	a.pending = rest
	return batch
}
func (a *Session) applyOperations(ctx context.Context, task *Task, all bool) (bool, error) {
	return a.applyOperationBatch(ctx, task, a.takeOperations(all))
}

func (a *Session) applyOperationBatch(ctx context.Context, task *Task, batch []pendingOperation) (bool, error) {
	defer a.session.notifyObservers()
	applied := false
	for i, p := range batch {
		op := p.operation
		var err error
		if op.reload != nil {
			patch, reloadErr := a.reloadPatch(ctx, *op.reload)
			if reloadErr != nil {
				p.handle.finish(nil, reloadErr)
				if op.NotifyOnError {
					a.mu.Lock()
					a.updateNotices = append(a.updateNotices, updateErrorNotice(nil))
					a.mu.Unlock()
					applied = true
				}
				continue
			}
			op.Update = &patch
		}
		if op.Update != nil {
			before := a.configuration()
			refresh := reloadRequest{}
			if op.reload != nil {
				refresh = *op.reload
			}
			next, validationErr := a.prepareUpdateWithResources(ctx, before, *op.Update, refresh.skills, refresh.docs)
			if validationErr != nil {
				p.handle.finish(nil, &ConfigError{validationErr})
				if op.NotifyOnError {
					if op.reload != nil {
						validationErr = nil
					}
					a.mu.Lock()
					a.updateNotices = append(a.updateNotices, updateErrorNotice(validationErr))
					a.mu.Unlock()
					applied = true
				}
				continue
			}
			catalogChange := op.Update.changesSkills() || op.Update.Subagents != nil || refresh.skills

			var message model.Message
			if !catalogChange {
				message = model.NewMessage(model.MessageInput{Role: model.User, Text: "[System notice]\nAgent configuration updated."})
			}
			err = a.commitTransition(message, nil, next)
			if err == nil && catalogChange {
				notice := catalogNotice(before, next, *op.Update)
				a.mu.Lock()
				a.updateNotices = append(a.updateNotices, notice)
				a.mu.Unlock()
			}
		} else {
			text := ""
			var content []model.ContentPart
			if op.Input != nil {
				text = op.Input.Text
				content = op.Input.Content
			} else if op.Message != nil {
				text = *op.Message
			} else {
				text = fmt.Sprintf("[Background %s %s completed]\n%s", op.Completion.Kind, op.Completion.ID, op.Completion.Text)
			}
			err = ctx.Err()
			if err == nil {
				taskID := ""
				if task != nil {
					taskID = task.id
				}
				receipt := operationCheckpoint(a.id, p, taskID, "applied", nil)
				err = a.commitTransition(model.NewMessage(model.MessageInput{Role: model.User, Text: text, Content: content}), receipt, nil)
			}
		}
		if err != nil {
			err = a.checkpointRejection(p, err)
		}
		p.handle.finish(task, err)
		if err != nil {
			for _, rest := range batch[i+1:] {
				rest.handle.finish(nil, a.checkpointRejection(rest, err))
			}
			return applied, err
		}
		applied = true
	}
	return applied, nil
}
func (a *Session) checkpointRejection(p pendingOperation, err error) error {
	if rejectErr := a.session.commitOperation(a.id, p, "", "rejected", err); rejectErr != nil {
		return errors.Join(err, rejectErr)
	}
	return err
}

func (a *Session) rejectPending(err error) {
	for _, p := range a.pending {
		p.handle.finish(nil, a.checkpointRejection(p, err))
	}
	a.pending = nil
	a.pendingBytes = 0
}

// Inbox returns this agent's broker routing identity, or empty when unbound.
func (a *Session) Inbox() messaging.QueueID {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.inbox == nil {
		return ""
	}
	return a.inbox.Inbox()
}

// applyIdleUpdates owns the scheduler reservation and never consumes user input.
func (a *Session) applyIdleUpdates(ctx context.Context) ([]pendingOperation, error) {
	batch := a.takeIdleUpdates()
	for _, p := range batch {
		p.handle.deferred = true
	}
	_, err := a.applyOperationBatch(ctx, nil, batch)
	return batch, err
}

func (a *Session) takeIdleUpdates() []pendingOperation {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.configurationFirstLocked() {
		return nil
	}
	var batch []pendingOperation
	selected := make(map[*OperationHandle]bool)
scan:
	for _, urgency := range []messaging.Urgency{messaging.Urgent, messaging.Normal} {
		for _, p := range a.pending {
			if p.operation.Urgency != urgency {
				continue
			}
			if p.operation.Update == nil && p.operation.reload == nil || len(batch) == a.session.limits.BatchSize {
				break scan
			}
			batch = append(batch, p)
			selected[p.handle] = true
		}
	}
	if len(batch) == 0 {
		return nil
	}
	rest := a.pending[:0]
	for _, p := range a.pending {
		if !selected[p.handle] {
			rest = append(rest, p)
		}
	}
	clear(a.pending[len(rest):])
	a.pending = rest
	return batch
}

// configurationFirstLocked requires agent.mu and follows operation priority.
func (a *Session) configurationFirstLocked() bool {
	for _, urgency := range []messaging.Urgency{messaging.Urgent, messaging.Normal} {
		for _, p := range a.pending {
			if p.operation.Urgency == urgency {
				return p.operation.Update != nil || p.operation.reload != nil
			}
		}
	}
	return false
}

// QueuedMessage describes a pending local user message.
type QueuedMessage struct {
	ID      OperationID
	Text    string
	Content []model.ContentPart
	Urgency messaging.Urgency
}

// QueuedMessages returns owned snapshots in effective delivery order.
func (a *Session) QueuedMessages() []QueuedMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []QueuedMessage
	for _, urgency := range []messaging.Urgency{messaging.Urgent, messaging.Normal} {
		for _, p := range a.pending {
			if p.operation.Input != nil && p.operation.Urgency == urgency {
				out = append(out, QueuedMessage{ID: p.handle.ID(), Text: p.operation.Input.Text, Content: append([]model.ContentPart{}, p.operation.Input.Content...), Urgency: urgency})
			}
			if p.operation.Message != nil && p.operation.Urgency == urgency {
				out = append(out, QueuedMessage{ID: p.handle.ID(), Text: *p.operation.Message, Urgency: urgency})
			}
		}
	}
	return out
}
