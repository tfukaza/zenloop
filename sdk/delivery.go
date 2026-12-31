package sdk

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/tfukaza/zenloop/sdk/internal/background"
	"github.com/tfukaza/zenloop/sdk/internal/delivery"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tracing"
)

// agentWorkQueue holds pending operations, work completions, and the agent's inbox.
type agentWorkQueue struct {
	pending         []pendingOperation
	pendingBytes    int
	completions     []background.Completion
	inbox           messaging.Agent
	inboxVersion    uint64
	inboxChecked    uint64
	awaitAssignment bool
	// A failed completion write disables further retries unless shutdown caused it.
	unrecordable bool
}

// WorkQueueConfig is copied at session construction and applies to all its agents.
// DisableIdleWakeup suppresses only broker-triggered idle tasks; active task
// boundaries, explicit starts, local submissions and completions remain enabled.
// Application-state changes alone do not trigger callbacks or scheduling.
type WorkQueueConfig struct {
	Limits            WorkQueueLimits
	DisableIdleWakeup bool
}

// WorkQueueLimits bounds one broker batch. Zero fields select 32 messages, 4 MiB
// of bodies, and 4 MiB of rendered text. These are independent of QueueLimits.
type WorkQueueLimits struct {
	MaxMessages      int
	MaxBytes         int
	MaxRenderedBytes int
}

func (l WorkQueueLimits) resolve() (WorkQueueLimits, error) {
	if l.MaxMessages < 0 || l.MaxBytes < 0 || l.MaxRenderedBytes < 0 {
		return l, fmt.Errorf("work queue limits must not be negative")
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
	RunStartDelivery       DeliveryReason = "run_start"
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
	return delivery.Format(ctx.Messages, ctx.Limits.MaxRenderedBytes)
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
	err = a.idleAdmissionErrorLocked(idleAdmission{order: agentFirst, action: actionDeliver, conversation: true})
	if err == nil {
		err = a.conversation.history.validate()
	}
	if err == nil {
		a.beginExclusiveLocked(AgentProcessingQueue)
	}
	a.mu.Unlock()
	if err != nil {
		return 0, err
	}
	defer func() {
		a.mu.Lock()
		a.finishExclusiveLocked(AgentProcessingQueue)
		a.mu.Unlock()
		a.runtime.signal()
	}()
	return a.deliverBatch(ctx, "", ExplicitDelivery, false)
}

func (a *Session) inboxCanWakeLocked() bool {
	return !a.runtime.workQueueConfig.DisableIdleWakeup && !a.workQueue.awaitAssignment && a.workQueue.inbox != nil && a.workQueue.inboxVersion != a.workQueue.inboxChecked
}

func (s *sessionRuntime) watchInbox(a *Session) {
	s.inFlightWork.Add(1)
	a.lifecycle.InFlight.Add(1)
	inbox := a.workQueue.inbox
	go func() {
		defer s.inFlightWork.Done()
		defer a.lifecycle.InFlight.Done()
		for {
			select {
			case <-a.lifecycle.Context.Done():
				return
			case _, ok := <-inbox.Notifications():
				if !ok {
					return
				}
				a.mu.Lock()
				a.workQueue.inboxVersion++
				disabled := s.workQueueConfig.DisableIdleWakeup
				idle := a.activeTaskLocked() == nil
				if disabled {
					a.workQueue.inboxChecked = a.workQueue.inboxVersion
				}
				a.mu.Unlock()
				if disabled {
					if idle {
						a.emitDeliveryEvent(a.lifecycle.Context, "", tracing.EventWakeSuppressed, deliveryEvent{Reason: IdleWakeupDelivery}, nil)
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
	if a.workQueue.inbox == nil {
		return 0, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	defer a.beginActivity(AgentActivityReadingInbox)()
	a.mu.Lock()
	a.workQueue.inboxChecked = a.workQueue.inboxVersion
	a.mu.Unlock()
	cfg := a.runtime.workQueueConfig
	definition := a.baselineDefinition()
	callbacks := definition.callbacks
	saved := 0
	var observed DeliveryContext
	batch, err := delivery.Consume(ctx, a.workQueue.inbox, messaging.ReadOptions{
		MaxMessages: cfg.Limits.MaxMessages, MaxBytes: cfg.Limits.MaxBytes, UrgentOnly: urgentOnly,
	}, func(saveCtx context.Context, messages []messaging.Message) error {
		if len(callbacks.AfterDelivery) > 0 {
			observed = a.deliveryContext(ctx, definition, reason, messages)
		}
		for _, before := range callbacks.BeforeDelivery {
			if err := before(a.deliveryContext(saveCtx, definition, reason, messages)); err != nil {
				return fmt.Errorf("before delivery callback: %w", err)
			}
		}
		if err := saveCtx.Err(); err != nil {
			return err
		}
		if reason == IdleWakeupDelivery && callbacks.ShouldWake != nil {
			wake, err := callbacks.ShouldWake(a.deliveryContext(saveCtx, definition, reason, messages))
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
			deliver, err := callbacks.ShouldDeliver(a.deliveryContext(saveCtx, definition, reason, messages))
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
			text, err = callbacks.FormatDelivery(a.deliveryContext(saveCtx, definition, reason, messages))
			if err != nil {
				return fmt.Errorf("format delivery callback: %w", err)
			}
		} else {
			text, err = delivery.Format(messages, cfg.Limits.MaxRenderedBytes)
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
		saved = len(messages)
		return a.flushTranscript()
	})
	if saved > 0 && err != nil {
		a.mu.Lock()
		a.failLocked()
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
	if batch.Count > 0 && len(callbacks.AfterDelivery) > 0 {
		for _, after := range callbacks.AfterDelivery {
			snapshot := observed
			snapshot.Agent = observed.Agent.Clone()
			snapshot.Messages = slices.Clone(observed.Messages)
			after(DeliveryResultContext{DeliveryContext: snapshot, Disposition: disposition, SavedMessages: saved, Err: err})
		}
	}
	if batch.Count > 0 && (saved > 0 || err == nil) {
		a.emitDeliveryEvent(ctx, taskID, kind, deliveryEvent{Reason: reason, Count: batch.Count, Bytes: batch.Bytes}, err)
	}
	return saved, err
}

func (a *Session) deliveryContext(ctx context.Context, definition *preparedDefinition, reason DeliveryReason, messages []messaging.Message) DeliveryContext {
	return DeliveryContext{Context: ctx, Agent: a.agentMetadataSnapshot(definition),
		Messages: slices.Clone(messages), Limits: a.runtime.workQueueConfig.Limits, Reason: reason}
}

// Inbox returns this agent's broker routing identity, or empty when unbound.
func (a *Session) Inbox() messaging.QueueID {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.workQueue.inbox == nil {
		return ""
	}
	return a.workQueue.inbox.Inbox()
}

// beginMessaging admits an identity-bound operation into both owners' lifetimes.
// runtime.mu fences new workers against shutdown; agent.mu fences deletion.
func (a *Session) beginMessaging(ctx context.Context) (messaging.Agent, context.Context, func(), error) {
	if ctx == nil {
		return nil, nil, nil, errNilContext
	}
	s := a.runtime
	s.mu.Lock()
	a.mu.Lock()
	err := a.lifecycleErrorLocked(agentFirst)
	switch {
	case err != nil:
	case ctx.Err() != nil:
		err = ctx.Err()
	case a.workQueue.inbox == nil:
		err = messaging.ErrUnsupported
	}
	if err != nil {
		a.mu.Unlock()
		s.mu.Unlock()
		return nil, nil, nil, err
	}
	inbox := a.workQueue.inbox
	s.inFlightWork.Add(1)
	a.lifecycle.InFlight.Add(1)
	a.mu.Unlock()
	s.mu.Unlock()
	opCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(a.lifecycle.Context, cancel)
	return inbox, opCtx, func() {
		stop()
		cancel()
		a.lifecycle.InFlight.Done()
		s.inFlightWork.Done()
	}, nil
}

// Send admits a direct message to the agent with the given ID. Its receipt
// confirms admission, not recipient processing.
func (a *Session) Send(ctx context.Context, agentID string, out messaging.Outgoing) (messaging.Receipt, error) {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return messaging.Receipt{}, err
	}
	defer finish()
	defer a.beginActivity(AgentActivitySendingMessage)()
	return inbox.Send(ctx, agentID, out)
}

// Publish admits a message to the subscribers of a channel. Its receipt
// confirms admission, not recipient processing.
func (a *Session) Publish(ctx context.Context, channelID messaging.QueueID, out messaging.Outgoing) (messaging.Receipt, error) {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return messaging.Receipt{}, err
	}
	defer finish()
	defer a.beginActivity(AgentActivitySendingMessage)()
	return inbox.Publish(ctx, channelID, out)
}

// CreateChannel creates a named channel and subscribes this agent as its owner.
func (a *Session) CreateChannel(ctx context.Context, name string, opts messaging.ChannelOptions) (messaging.QueueID, error) {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return "", err
	}
	defer finish()
	defer a.beginActivity(AgentActivityManagingChannels)()
	id, err := inbox.CreateChannel(ctx, name, opts)
	if err == nil {
		a.observeChannel(id, name, false)
	}
	return id, err
}

// Subscribe joins an existing named channel through the broker's authorization policy.
func (a *Session) Subscribe(ctx context.Context, name string, opts messaging.ChannelOptions) (messaging.QueueID, error) {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return "", err
	}
	defer finish()
	defer a.beginActivity(AgentActivityManagingChannels)()
	id, err := inbox.Subscribe(ctx, name, opts)
	if err == nil {
		a.observeChannel(id, name, false)
	}
	return id, err
}

// Unsubscribe leaves a channel and discards this member's unread copies. It
// waits for affected saves; cancellation preserves membership until commit.
func (a *Session) Unsubscribe(ctx context.Context, channelID messaging.QueueID) error {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return err
	}
	defer finish()
	defer a.beginActivity(AgentActivityManagingChannels)()
	return inbox.Unsubscribe(ctx, channelID)
}

// Channels lists named channels visible through this agent's authorization policy.
func (a *Session) Channels(ctx context.Context) ([]messaging.ChannelInfo, error) {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	defer a.beginActivity(AgentActivityListingChannels)()
	a.mu.Lock()
	version := a.agentContext.channelVersion
	a.mu.Unlock()
	channels, err := inbox.Channels(ctx)
	if err == nil {
		a.mu.Lock()
		if a.agentContext.channelVersion == version {
			a.agentContext.channels = make(map[string]RuntimeCatalogFact, len(channels))
			a.agentContext.channelsListed = true
			for _, channel := range channels {
				fact := channelFact(channel.ID, channel.Name)
				a.agentContext.channels[fact.Key] = fact
			}
			a.agentContext.channelVersion++
		}
		a.mu.Unlock()
	}
	return channels, err
}

// DeleteChannel uses agent authorization, which defaults to the original owner's
// registration. Unread messages require explicit Discard; inboxes cannot be deleted.
func (a *Session) DeleteChannel(ctx context.Context, channelID messaging.QueueID, opts messaging.DeleteChannelOptions) error {
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return err
	}
	defer finish()
	defer a.beginActivity(AgentActivityManagingChannels)()
	err = inbox.DeleteChannel(ctx, channelID, opts)
	if err == nil {
		a.observeChannel(channelID, "", true)
	}
	return err
}

// PeekMessages inspects this agent's inbox without draining it. Count and body
// byte budgets must be positive and no greater than session delivery limits.
// Like broker Peek, it does not wait, even when opts.Wait is true.
func (a *Session) PeekMessages(ctx context.Context, opts messaging.ReadOptions) ([]messaging.Message, error) {
	limits := a.runtime.workQueueConfig.Limits
	if opts.MaxMessages <= 0 || opts.MaxMessages > limits.MaxMessages || opts.MaxBytes <= 0 || opts.MaxBytes > limits.MaxBytes {
		return nil, fmt.Errorf("%w: inspection exceeds delivery limits", messaging.ErrInvalidArgument)
	}
	inbox, ctx, finish, err := a.beginMessaging(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	defer a.beginActivity(AgentActivityReadingInbox)()
	return inbox.Peek(ctx, opts)
}
