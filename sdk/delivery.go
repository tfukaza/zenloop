package sdk

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

// DeliveryConfig is copied at session construction and applies to all its agents.
// DisableIdleWakeup suppresses only broker-triggered idle tasks; active task
// boundaries, explicit starts, local submissions and completions remain enabled.
// Application-state changes alone do not trigger callbacks or scheduling.
type DeliveryConfig struct {
	Limits            DeliveryLimits
	DisableIdleWakeup bool
}

// DeliveryLimits bounds one broker batch. Zero fields select 32 messages, 4 MiB
// of bodies, and 4 MiB of rendered text. These are independent of QueueLimits.
type DeliveryLimits struct {
	MaxMessages      int
	MaxBytes         int
	MaxRenderedBytes int
}

func (l DeliveryLimits) resolve() (DeliveryLimits, error) {
	if l.MaxMessages < 0 || l.MaxBytes < 0 || l.MaxRenderedBytes < 0 {
		return l, fmt.Errorf("delivery limits must not be negative")
	}
	if l.MaxMessages == 0 {
		l.MaxMessages = 32
	}
	if l.MaxBytes == 0 {
		l.MaxBytes = 4 << 20
	}
	if l.MaxRenderedBytes == 0 {
		l.MaxRenderedBytes = 4 << 20
	}
	return l, nil
}

// DeliveryReason identifies the safe boundary that requested broker delivery.
type DeliveryReason string

const (
	ExplicitDelivery       DeliveryReason = "explicit"
	TaskStartDelivery      DeliveryReason = "task_start"
	UrgentBoundaryDelivery DeliveryReason = "urgent_boundary"
	CompletionDelivery     DeliveryReason = "completion"
	IdleWakeupDelivery     DeliveryReason = "idle_wakeup"
)

// DeliveryDisposition describes how a reserved batch finished.
type DeliveryDisposition string

const (
	DeliveryDelivered           DeliveryDisposition = "delivered"
	DeliveryDeferredDisposition DeliveryDisposition = "deferred"
	DeliveryWakeSuppressed      DeliveryDisposition = "wake_suppressed"
	DeliveryFailed              DeliveryDisposition = "failed"
)

// DefaultShouldDeliver permits the complete eligible batch unless canceled.
func DefaultShouldDeliver(ctx DeliveryContext) (bool, error) {
	if ctx.Context == nil {
		return false, messaging.ErrInvalidArgument
	}
	return true, ctx.Err()
}

// DefaultShouldWake permits eligible inbox work to wake an idle agent.
func DefaultShouldWake(ctx DeliveryContext) (bool, error) {
	return DefaultShouldDeliver(ctx)
}

// DefaultFormatDelivery preserves message identity, sender, destination and body
// in user-role text. It checks the complete byte budget before allocating output.
func DefaultFormatDelivery(ctx DeliveryContext) (string, error) {
	if ctx.Context == nil || ctx.Limits.MaxRenderedBytes <= 0 {
		return "", messaging.ErrInvalidArgument
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return formatDelivery(ctx.Messages, ctx.Limits.MaxRenderedBytes)
}

// DeliverPending commits one bounded broker batch to history without running a
// model. It requires an idle, valid, nonstopped agent and honors delivery callbacks,
// but bypasses idle wake policy. Zero means empty or deferred. Count reports
// saved messages even if broker finalization then fails; that error fences the
// agent against retry. Independent new arrivals may still trigger enabled wakeups.
func (a *Session) DeliverPending(ctx context.Context) (int, error) {
	_, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return 0, err
	}
	defer finish()
	if err := a.wake(ctx); err != nil {
		return 0, a.admissionError(err, agentFirst)
	}
	a.mu.Lock()
	err = a.idleAdmissionErrorLocked(idleAdmission{order: agentFirst, conversation: true, resumed: true})
	if err == nil {
		err = a.history.validate()
	}
	if err == nil {
		a.scheduling = true
	}
	a.mu.Unlock()
	if err != nil {
		return 0, err
	}
	defer func() {
		a.mu.Lock()
		a.scheduling = false
		a.mu.Unlock()
		a.session.signal()
	}()
	return a.deliverBatch(ctx, "", ExplicitDelivery, false)
}

func (a *Session) inboxCanWakeLocked() bool {
	return !a.session.delivery.DisableIdleWakeup && !a.awaitAssignment && a.inbox != nil && a.inboxVersion != a.inboxChecked
}

func (s *sessionRuntime) watchInbox(a *Session) {
	s.workers.Add(1)
	a.workers.Add(1)
	inbox := a.inbox
	go func() {
		defer s.workers.Done()
		defer a.workers.Done()
		for {
			select {
			case <-a.ctx.Done():
				return
			case _, ok := <-inbox.Notifications():
				if !ok {
					return
				}
				a.mu.Lock()
				a.inboxVersion++
				disabled := s.delivery.DisableIdleWakeup
				idle := a.active == nil
				if disabled {
					a.inboxChecked = a.inboxVersion
				}
				a.mu.Unlock()
				if disabled {
					if idle {
						a.emitDeliveryEvent(a.ctx, "", tracing.EventWakeSuppressed, deliveryEvent{Reason: IdleWakeupDelivery}, nil)
					}
					continue
				}
				s.signal()
			}
		}
	}()
}

var (
	errDeliveryDeferred = errors.New("delivery deferred by policy")
	errWakeSuppressed   = errors.New("idle wakeup suppressed by policy")
)

// deliverBatch requires task ownership or the exclusive idle scheduling reservation.
// The private handler sentinels abort consumption without turning policy into an
// SDK failure. Brokers may observe these as aborted save reservations.
func (a *Session) deliverBatch(ctx context.Context, taskID string, reason DeliveryReason, urgentOnly bool) (int, error) {
	if a.inbox == nil {
		return 0, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	a.mu.Lock()
	a.inboxChecked = a.inboxVersion
	a.mu.Unlock()
	cfg := a.session.delivery
	definition := a.configuration()
	callbacks := definition.callbacks
	saved, count, bytes := 0, 0, 0
	var observed DeliveryContext
	_, err := a.inbox.Consume(ctx, messaging.ReadOptions{MaxMessages: cfg.Limits.MaxMessages, MaxBytes: cfg.Limits.MaxBytes, UrgentOnly: urgentOnly}, func(saveCtx context.Context, messages []messaging.Message) error {
		count = len(messages)
		if count == 0 {
			return nil
		}
		for _, message := range messages {
			bytes += len(message.Body)
		}
		if len(callbacks.AfterDelivery) > 0 {
			observed = a.deliveryContext(ctx, definition, taskID, reason, messages)
		}
		for _, before := range callbacks.BeforeDelivery {
			if err := before(a.deliveryContext(saveCtx, definition, taskID, reason, messages)); err != nil {
				return fmt.Errorf("before delivery callback: %w", err)
			}
		}
		if err := saveCtx.Err(); err != nil {
			return err
		}
		if reason == IdleWakeupDelivery && callbacks.ShouldWake != nil {
			wake, err := callbacks.ShouldWake(a.deliveryContext(saveCtx, definition, taskID, reason, messages))
			if err != nil {
				return fmt.Errorf("should wake callback: %w", err)
			}
			if err := saveCtx.Err(); err != nil {
				return err
			}
			if !wake {
				return errWakeSuppressed
			}
		}
		if callbacks.ShouldDeliver != nil {
			deliver, err := callbacks.ShouldDeliver(a.deliveryContext(saveCtx, definition, taskID, reason, messages))
			if err != nil {
				return fmt.Errorf("should deliver callback: %w", err)
			}
			if err := saveCtx.Err(); err != nil {
				return err
			}
			if !deliver {
				return errDeliveryDeferred
			}
		}
		var text string
		var err error
		if callbacks.FormatDelivery != nil {
			text, err = callbacks.FormatDelivery(a.deliveryContext(saveCtx, definition, taskID, reason, messages))
			if err != nil {
				return fmt.Errorf("format delivery callback: %w", err)
			}
		} else {
			text, err = formatDelivery(messages, cfg.Limits.MaxRenderedBytes)
		}
		if err != nil {
			return err
		}
		if len(text) == 0 {
			return fmt.Errorf("%w: delivery text is empty", messaging.ErrInvalidArgument)
		}
		if len(text) > cfg.Limits.MaxRenderedBytes {
			return messaging.ErrTooLarge
		}
		if err := saveCtx.Err(); err != nil {
			return err
		}
		if err := a.appendMessage(model.NewMessage(model.MessageInput{Role: model.User, Text: text})); err != nil {
			return err
		}
		saved = count
		return a.flushTranscript()
	})
	if saved > 0 && err != nil {
		a.mu.Lock()
		a.failed = true
		a.rejectPending(ErrAgentFailed)
		a.mu.Unlock()
	}
	kind, disposition := tracing.EventDeliveryCommitted, DeliveryDelivered
	if errors.Is(err, errDeliveryDeferred) {
		kind, disposition, err = tracing.EventDeliveryDeferred, DeliveryDeferredDisposition, nil
	} else if errors.Is(err, errWakeSuppressed) {
		kind, disposition, err = tracing.EventWakeSuppressed, DeliveryWakeSuppressed, nil
	} else if err != nil {
		disposition = DeliveryFailed
	}
	if count > 0 && len(callbacks.AfterDelivery) > 0 {
		for _, after := range callbacks.AfterDelivery {
			snapshot := observed
			snapshot.Agent = observed.Agent.Clone()
			snapshot.Messages = slices.Clone(observed.Messages)
			after(DeliveryResultContext{DeliveryContext: snapshot, Disposition: disposition, SavedMessages: saved, Err: err})
		}
	}
	if count > 0 && (saved > 0 || err == nil) {
		a.emitDeliveryEvent(ctx, taskID, kind, deliveryEvent{Reason: reason, Count: count, Bytes: bytes}, err)
	}
	return saved, err
}

func (a *Session) deliveryContext(ctx context.Context, definition *preparedDefinition, taskID string, reason DeliveryReason, messages []messaging.Message) DeliveryContext {
	return DeliveryContext{Context: ctx, Agent: a.agentContext(definition), TaskID: taskID,
		Messages: slices.Clone(messages), Limits: a.session.delivery.Limits, Reason: reason}
}

func formatDelivery(messages []messaging.Message, maxBytes int) (string, error) {
	size := 0
	for _, message := range messages {
		for _, part := range []string{"[Message ", string(message.ID), " from ", message.From, " to ", string(message.Queue), "]\n", message.Body, "\n"} {
			if len(part) > maxBytes-size {
				return "", messaging.ErrTooLarge
			}
			size += len(part)
		}
	}
	var text strings.Builder
	text.Grow(size)
	for _, message := range messages {
		text.WriteString("[Message ")
		text.WriteString(string(message.ID))
		text.WriteString(" from ")
		text.WriteString(message.From)
		text.WriteString(" to ")
		text.WriteString(string(message.Queue))
		text.WriteString("]\n")
		text.WriteString(message.Body)
		text.WriteByte('\n')
	}
	return text.String(), nil
}
