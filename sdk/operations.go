package sdk

import (
 "github.com/tfukaza/zenloop/sdk/internal/lifecycle"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/tfukaza/zenloop/sdk/internal/execution"

	"github.com/tfukaza/zenloop/sdk/internal/queue"

	"github.com/tfukaza/zenloop/sdk/internal/identity"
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
	Update     *AgentUpdate
	Completion *BackgroundCompletion
	Urgency    messaging.Urgency
	// NotifyOnError records feedback if an admitted update is rejected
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
	err      error
}

func (h *OperationHandle) Done() <-chan struct{} { return h.done }

func (h *OperationHandle) Wait(ctx context.Context) error {
	select {
	case <-h.done:
	default:
		select {
		case <-h.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return h.err
}

func (h *OperationHandle) finish(err error) {
	h.err = err
	if !h.deferred {
		close(h.done)
	}
}

type pendingOperation struct {
	operation Operation
	handle    *OperationHandle
	bytes     int
}

func (p pendingOperation) Urgency() messaging.Urgency { return p.operation.Urgency }

func (p pendingOperation) Configuration() bool {
	return p.operation.Update != nil || p.operation.reload != nil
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
	// A deleted agent says so before its arguments are judged.
	if err := a.lifecycleError(agentFirst); err == ErrAgentDeleted {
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
	if op.Update != nil {
		n++
	}
	if op.Completion != nil {
		n++
	}
	if n != 1 || op.Urgency > messaging.Normal {
		return nil, &ConfigError{errors.New("exactly one operation payload and a valid urgency are required")}
	}
	if op.Checkpoint && op.Input == nil {
		return nil, &ConfigError{errors.New("only user messages can request an admission checkpoint")}
	}
	if op.NotifyOnError && op.Update == nil && op.reload == nil {
		return nil, &ConfigError{errors.New("NotifyOnError requires an update")}
	}
	bytes := 0
	if op.Input != nil {
		v := *op.Input
		parts, n, err := execution.FreezeInput(v.Text, v.Content)
		if err != nil {
			return nil, &ConfigError{Err: err}
		}
		v.Content = parts
		op.Input = &v
		bytes = n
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
	a.runtime.mu.Lock()
	defer a.runtime.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.lifecycleErrorLocked(agentFirst); err != nil {
		return nil, err
	}
	if a.state == lifecycle.Retiring {
		return nil, ErrBusy
	}
	if a.state == lifecycle.Failed {
		return nil, ErrAgentFailed
	}
	if a.parentID != "" && !a.hasAssignmentLocked() && op.Update == nil && op.reload == nil {
		return nil, ErrNotStarted
	}
	if (a.state == lifecycle.Stopping || a.state == lifecycle.Stopped) && op.Update == nil && op.reload == nil {
		return nil, ErrAgentStopped
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(a.delivery.pending) >= a.runtime.limits.MaxPending || bytes > a.runtime.limits.MaxBytes-a.delivery.pendingBytes {
		return nil, messaging.ErrFull
	}
	h := &OperationHandle{id: OperationID(identity.Opaque()), done: make(chan struct{})}
	pending := pendingOperation{op, h, bytes}
	if err := a.runtime.commitOperation(a.id, pending, OperationPending, nil); err != nil {
		return nil, err
	}
	a.delivery.pending = append(a.delivery.pending, pending)
	a.delivery.pendingBytes += bytes
	a.runtime.signal()
	return h, nil
}

func (a *Session) takeOperations(all bool) []pendingOperation {
	defer a.runtime.notifyObservers()
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.takeOperationsLocked(all)
}

func (a *Session) takeOperationsLocked(all bool) []pendingOperation {
	remaining, batch := queue.Take(a.delivery.pending, a.runtime.limits.BatchSize, all)
	for _, p := range batch {
		a.delivery.pendingBytes -= p.bytes
	}
	a.delivery.pending = remaining
	return batch
}

func (a *Session) applyOperations(ctx context.Context, task *sessionTask, all bool) (bool, error) {
	return a.applyOperationBatch(ctx, task, a.takeOperations(all))
}

func (a *Session) applyOperationBatch(ctx context.Context, task *sessionTask, batch []pendingOperation) (bool, error) {
	defer a.runtime.notifyObservers()
	applied := false
	scope := RuntimeContextRecord{}
	if task != nil {
		scope.runID = task.id
	}
	rejectRemaining := func(start int, err error) {
		for _, rest := range batch[start:] {
			rest.handle.finish(a.checkpointRejection(rest, err))
		}
	}
	for i, p := range batch {
		op := p.operation
		var err error
		if op.reload != nil {
			patch, reloadErr := a.reloadPatch(ctx, *op.reload)
			if reloadErr != nil {
				p.handle.finish(reloadErr)
				if op.NotifyOnError {
					if err := a.appendRuntimeEvent(configurationRejectionText(nil), scope); err != nil {
						rejectRemaining(i+1, err)
						return applied, err
					}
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
				p.handle.finish(&ConfigError{validationErr})
				if op.NotifyOnError {
					if op.reload != nil {
						validationErr = nil
					}
					if err := a.appendRuntimeEvent(configurationRejectionText(validationErr), scope); err != nil {
						rejectRemaining(i+1, err)
						return applied, err
					}
					applied = true
				}
				continue
			}
			err = a.refreshRuntimeContext(ctx, next, next)
		} else {
			text := ""
			var content []model.ContentPart
			if op.Input != nil {
				text = op.Input.Text
				content = op.Input.Content
			} else {
				text = fmt.Sprintf("[Background %s %s completed]\n%s", op.Completion.Kind, op.Completion.ID, op.Completion.Text)
			}
			err = ctx.Err()
			if err == nil {
				receipt := operationCheckpoint(a.id, p, OperationApplied, nil)
				err = a.commitTransition(ContextMessage{Message: model.NewMessage(model.MessageInput{Role: model.User, Text: text, Content: content})}, receipt)
			}
		}
		if err != nil {
			err = a.checkpointRejection(p, err)
		}
		p.handle.finish(err)
		if err != nil {
			rejectRemaining(i+1, err)
			return applied, err
		}
		applied = true
	}
	return applied, nil
}

func (a *Session) checkpointRejection(p pendingOperation, err error) error {
	if rejectErr := a.runtime.commitOperation(a.id, p, OperationRejected, err); rejectErr != nil {
		return errors.Join(err, rejectErr)
	}
	return err
}

func (a *Session) rejectPending(err error) {
	for _, p := range a.delivery.pending {
		p.handle.finish(a.checkpointRejection(p, err))
	}
	a.delivery.pending = nil
	a.delivery.pendingBytes = 0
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
	remaining, batch := queue.TakeConfiguration(a.delivery.pending, a.runtime.limits.BatchSize)
	a.delivery.pending = remaining
	return batch
}

// configurationFirstLocked requires agent.mu and follows operation priority.
func (a *Session) configurationFirstLocked() bool {
	return queue.ConfigurationFirst(a.delivery.pending)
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
		for _, p := range a.delivery.pending {
			if p.operation.Input != nil && p.operation.Urgency == urgency {
				out = append(out, QueuedMessage{ID: p.handle.ID(), Text: p.operation.Input.Text, Content: slices.Clone(p.operation.Input.Content), Urgency: urgency})
			}
		}
	}
	return out
}
