package sdk

import (
	"context"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/model"

	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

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

// DeliveryContext contains independently owned metadata and message headers.
// Strings are immutable. Changing this snapshot cannot alter the selected batch,
// resolved limits, or another callback's snapshot. TaskID is empty outside a task.
type DeliveryContext struct {
	context.Context
	Agent    *agentctx.Agent
	TaskID   string
	Messages []messaging.Message
	Limits   DeliveryLimits
	Reason   DeliveryReason
}

// BeforeDeliveryCallback gates a reserved, nonempty delivery batch. An error
// retains the batch. Callbacks run outside state locks under the agent's delivery
// reservation; they must honor cancellation and not synchronously wait on their
// own agent or broker operations.
type BeforeDeliveryCallback func(DeliveryContext) error

// AfterDeliveryCallback observes the final outcome of one reserved batch, even
// when a gate rejects it or cancellation interrupts delivery. It completes before
// the agent reservation is released and cannot change the recorded outcome.
type AfterDeliveryCallback func(DeliveryResultContext)

// ShouldDeliverCallback decides whether a reserved batch may enter history.
// False retains the complete batch without reporting an SDK failure.
type ShouldDeliverCallback func(DeliveryContext) (bool, error)

// ShouldWakeCallback decides whether inbox work may wake an idle agent. It does
// not apply to active-task delivery or explicit DeliverPending calls.
type ShouldWakeCallback func(DeliveryContext) (bool, error)

// FormatDeliveryCallback renders the batch as one user-role history message.
// The result must be nonempty and fit the configured rendered-byte limit.
type FormatDeliveryCallback func(DeliveryContext) (string, error)

// DeliveryDisposition describes how a reserved batch finished.
type DeliveryDisposition string

const (
	DeliveryDelivered           DeliveryDisposition = "delivered"
	DeliveryDeferredDisposition DeliveryDisposition = "deferred"
	DeliveryWakeSuppressed      DeliveryDisposition = "wake_suppressed"
	DeliveryFailed              DeliveryDisposition = "failed"
)

// DeliveryResultContext owns the selected batch and its final outcome.
// SavedMessages counts messages inserted into history, including when broker
// finalization subsequently fails. A failed finalization fences retries.
type DeliveryResultContext struct {
	DeliveryContext
	Disposition   DeliveryDisposition
	SavedMessages int
	Err           error
}

// DeliveryConfig is copied at session construction and applies to all its agents.
// DisableIdleWakeup suppresses only broker-triggered idle tasks; active task
// boundaries, explicit starts, local submissions and completions remain enabled.
// Application-state changes alone do not trigger callbacks or scheduling.
type DeliveryConfig struct {
	Limits            DeliveryLimits
	DisableIdleWakeup bool
}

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

// deliveryEvent describes a body-free batch outcome. Bytes counts original bodies.
type deliveryEvent struct {
	Reason DeliveryReason
	Count  int
	Bytes  int
}

// Clients returns the invoking agent's immutable provider client registry.
func (c DeliveryContext) Clients() *model.ClientSet { return c.Agent.Clients() }
