package sdk

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tracing"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/work"
)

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

func (s *sessionRuntime) brokerUnregister(ctx context.Context) error {
	err := s.broker.Unregister(ctx, s.root.id)
	if errors.Is(err, messaging.ErrUnregistered) || errors.Is(err, messaging.ErrClosed) {
		return nil
	}
	return err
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
		if a.session.tracing != nil {
			a.emitWorkEvent(ctx, taskID, diagnosticEvent{Kind: kind, Delivery: &deliveryEvent{Reason: reason, Count: count, Bytes: bytes}, Err: err})
		}
	}
	return saved, err
}

func (a *Session) deliveryContext(ctx context.Context, definition *preparedDefinition, taskID string, reason DeliveryReason, messages []messaging.Message) DeliveryContext {
	return DeliveryContext{Context: ctx, Agent: a.agentContext(definition), TaskID: taskID,
		Messages: slices.Clone(messages), Limits: a.session.delivery.Limits, Reason: reason}
}

func (a *Session) emitDeliveryEvent(ctx context.Context, taskID string, kind string, delivery deliveryEvent, err error) {
	if a.session.tracing != nil {
		a.emitWorkEvent(ctx, taskID, diagnosticEvent{Kind: kind, Delivery: &delivery, Err: err})
	}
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

type completion struct {
	id     string
	kind   work.Kind
	name   string
	status work.Status
	text   string
	data   tool.Result
	err    error
}

func (c completion) message() string {
	var b strings.Builder
	b.WriteString("<background-result id=\"")
	_ = xml.EscapeText(&b, []byte(c.id))
	b.WriteString("\" kind=\"")
	_ = xml.EscapeText(&b, []byte(c.kind))
	b.WriteString("\" name=\"")
	_ = xml.EscapeText(&b, []byte(c.name))
	b.WriteString("\"><status>")
	b.WriteString(string(c.status))
	b.WriteString("</status><output>")
	if c.kind == work.ToolKind {
		result := model.ToolResultInput{CallID: c.id, Name: c.name, Data: c.data.Data, Content: c.data.Content}
		if c.err != nil {
			result.Error = &model.ToolError{Message: c.err.Error()}
		}
		_ = xml.EscapeText(&b, []byte(model.NewToolResult(result).Envelope()))
	} else {
		_ = xml.EscapeText(&b, []byte(c.text))
	}
	b.WriteString("</output>")
	if c.err != nil {
		b.WriteString("<error>")
		_ = xml.EscapeText(&b, []byte(c.err.Error()))
		b.WriteString("</error>")
	}
	b.WriteString("</background-result>")
	return b.String()
}

func (a *Session) drainCompletions(ctx context.Context) (bool, error) {
	applied := false
	for {
		a.mu.Lock()
		if len(a.completions) == 0 {
			a.mu.Unlock()
			return applied, nil
		}
		c := a.completions[0]
		a.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return applied, err
		}
		input := model.MessageInput{Role: model.User, Text: c.message()}
		if c.kind == work.ToolKind {
			result := model.ToolResultInput{CallID: c.id, Name: c.name, Data: c.data.Data, Content: c.data.Content}
			if c.err != nil {
				result.Error = &model.ToolError{Message: c.err.Error()}
			}
			input.BackgroundResults = []model.ToolResult{model.NewToolResult(result)}
			for _, part := range result.Content {
				if !part.Image.Empty() {
					if input.Content == nil {
						input.Content = []model.ContentPart{{Text: input.Text}}
					}
					input.Content = append(input.Content, part)
				}
			}
		}
		if err := a.appendMessage(model.NewMessage(input)); err != nil {
			return applied, err
		}
		a.mu.Lock()
		a.completions[0] = completion{}
		a.completions = a.completions[1:]
		if len(a.completions) == 0 {
			a.completions = nil
		}
		a.mu.Unlock()
		applied = true
	}
}

func (a *Session) backgroundNotice() string {
	var b strings.Builder
	for _, i := range a.runningBackground() {
		if b.Len() == 0 {
			b.WriteString("<background-work>\n")
		}
		fmt.Fprintf(&b, "<%s id=\"", i.Kind)
		_ = xml.EscapeText(&b, []byte(i.ID))
		b.WriteString("\" name=\"")
		_ = xml.EscapeText(&b, []byte(i.Name))
		b.WriteString("\" status=\"running\" />\n")
	}
	if b.Len() == 0 {
		return ""
	}
	b.WriteString("</background-work>")
	return b.String()
}
