package sdk

import (
	"context"
	"testing"

	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/model"
)

type unreadInbox struct{ messaging.Agent }

// The scheduler and idle waits share schedulableLocked, so its rule is fixed
// here case by case: what is queued, who may run it, and what blocks progress.
func TestSchedulableLocked(t *testing.T) {
	input, update := "queued", &AgentUpdate{}
	queueInput := func(a *Session) {
		a.pending = append(a.pending, pendingOperation{operation: Operation{Input: &UserMessage{Text: input}, Urgency: messaging.Urgent}})
	}
	queueUpdate := func(a *Session) {
		a.pending = append(a.pending, pendingOperation{operation: Operation{Update: update, Urgency: messaging.Urgent}})
	}
	complete := func(a *Session) { a.completions = []completion{{id: "work"}} }
	unread := func(a *Session) { a.inbox, a.inboxVersion = unreadInbox{}, 1 }
	continued := func(a *Session) { a.continuation = true }
	unstarted := func(a *Session) { a.started = false }
	root := func(a *Session) { a.started, a.parentID = false, "" }
	failed := func(a *Session) { a.failed = true }
	stopped := func(a *Session) { a.suppressResume = true }
	invalid := func(a *Session) {
		a.history.appendEntry(ContextMessage{ID: "orphan", Message: model.NewMessage(model.MessageInput{Role: model.Tool})})
	}
	unrecordable := func(a *Session) { a.unrecordable = true }
	closed := func(a *Session) { a.teardown.BeginClose() }
	deleting := func(a *Session) { a.teardown.BeginDelete() }
	for _, test := range []struct {
		name     string
		state    []func(*Session)
		capacity bool
		want     bool
	}{
		{"nothing queued", nil, true, false},
		{"input", []func(*Session){queueInput}, true, true},
		{"input without capacity", []func(*Session){queueInput}, false, false},
		{"input for a stopped agent", []func(*Session){queueInput, stopped}, true, false},
		{"input for a failed agent", []func(*Session){queueInput, failed}, true, false},
		{"input with an invalid conversation is still taken, to be rejected", []func(*Session){queueInput, invalid}, true, true},
		{"configuration first for an unstarted child", []func(*Session){queueUpdate, unstarted}, false, true},
		{"configuration first for a stopped agent", []func(*Session){queueUpdate, stopped}, true, true},
		{"configuration first for a failed agent", []func(*Session){queueUpdate, failed}, true, false},
		{"completion", []func(*Session){complete}, false, true},
		{"completion for a failed agent", []func(*Session){complete, failed}, true, true},
		{"completion for a stopped agent", []func(*Session){complete, stopped}, true, true},
		{"completion for an unstarted child", []func(*Session){complete, unstarted}, true, false},
		{"completion with an invalid conversation", []func(*Session){complete, invalid}, true, false},
		{"completion whose recording already failed", []func(*Session){complete, failed, unrecordable}, true, false},
		{"unread message", []func(*Session){unread}, true, true},
		{"unread message without capacity", []func(*Session){unread}, false, false},
		{"unread message for an unstarted child", []func(*Session){unread, unstarted}, true, false},
		{"unread message for a root that never started", []func(*Session){unread, root}, true, true},
		{"unread message for a stopped agent", []func(*Session){unread, stopped}, true, false},
		{"unread message for a failed agent", []func(*Session){unread, failed}, true, false},
		{"unread message with an invalid conversation", []func(*Session){unread, invalid}, true, false},
		{"continuation", []func(*Session){continued}, true, true},
		{"continuation without capacity", []func(*Session){continued}, false, false},
		{"continuation with an invalid conversation", []func(*Session){continued, invalid}, true, false},
		{"closed agent", []func(*Session){queueInput, complete, closed}, true, false},
		{"deleting agent", []func(*Session){queueInput, complete, deleting}, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			a := &Session{session: &sessionRuntime{ctx: t.Context()}, ctx: t.Context(), parentID: "parent", started: true}
			for _, apply := range test.state {
				apply(a)
			}
			if got := a.schedulableLocked(test.capacity); got != test.want {
				t.Fatalf("schedulable = %v, want %v", got, test.want)
			}
		})
	}
	t.Run("closed session", func(t *testing.T) {
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		a := &Session{session: &sessionRuntime{ctx: ended}, ctx: t.Context(), parentID: "parent", started: true}
		queueInput(a)
		if a.schedulableLocked(true) {
			t.Fatal("agent of a closed session is schedulable")
		}
	})
}

// Work queued behind an interrupted task or a failed recording is rejected
// with the agent's ending when the agent has ended, including in the moment
// after the backend context ended and before the close has marked the session.
func TestInterruptionReason(t *testing.T) {
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for _, test := range []struct {
		name    string
		session context.Context
		state   func(*Session)
		want    error
	}{
		{"open agent", t.Context(), func(*Session) {}, ErrAgentFailed},
		{"backend ended before the close ran", ended, func(*Session) {}, ErrSessionClosed},
		{"closed agent", t.Context(), func(a *Session) { a.teardown.BeginClose() }, ErrSessionClosed},
		{"deleted agent", ended, func(a *Session) { a.teardown.BeginDelete() }, ErrAgentDeleted},
	} {
		t.Run(test.name, func(t *testing.T) {
			a := &Session{session: &sessionRuntime{ctx: test.session}, ctx: test.session}
			test.state(a)
			if got := a.interruptionLocked(); got != test.want {
				t.Fatalf("got %v, want %v", got, test.want)
			}
		})
	}
}
