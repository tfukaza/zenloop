package sdk

import (
	"context"
	"errors"
)

// AgentState is the lifecycle of a session and its active task.
type AgentState string

const (
	AgentUnassigned               AgentState = "unassigned"
	AgentIdle                     AgentState = "idle"
	AgentPreparingTask            AgentState = "preparing_task"
	AgentRunning                  AgentState = "running"
	AgentFinishingTask            AgentState = "finishing_task"
	AgentProcessingQueue          AgentState = "processing_queue"
	AgentEditingContext           AgentState = "editing_context"
	AgentPreparingChildren        AgentState = "preparing_children"
	AgentStopping                 AgentState = "stopping"
	AgentStopped                  AgentState = "stopped"
	AgentFailed                   AgentState = "failed"
	AgentRetiring                 AgentState = "retiring"
	AgentClosing                  AgentState = "closing"
	AgentClosed                   AgentState = "closed"
	AgentClosingWithDeletePending AgentState = "closing_with_delete_pending"
	AgentDeleting                 AgentState = "deleting"
	AgentRemoving                 AgentState = "removing"
	AgentDeleted                  AgentState = "deleted"
)

// Deleting reports whether deletion owns admission, including a completed deletion.
func (state AgentState) Deleting() bool {
	switch state {
	case AgentClosingWithDeletePending, AgentDeleting, AgentRemoving, AgentDeleted:
		return true
	default:
		return false
	}
}

func (state AgentState) live() bool {
	return state != AgentClosing && state != AgentClosed && !state.Deleting()
}

func (state AgentState) ending() bool {
	return state == AgentClosing || state.Deleting() && state != AgentDeleted
}

func (state AgentState) exclusive() bool {
	switch state {
	case AgentPreparingTask, AgentProcessingQueue, AgentEditingContext, AgentPreparingChildren:
		return true
	default:
		return false
	}
}

func (state AgentState) busy() bool {
	return state.exclusive() || state == AgentRunning || state == AgentFinishingTask || state == AgentStopping
}

func (state AgentState) resumable(root bool) bool {
	return state == AgentIdle || state == AgentUnassigned && root
}

func (state AgentState) endingState(remove bool) AgentState {
	if remove && !state.Deleting() {
		switch state {
		case AgentClosing:
			return AgentClosingWithDeletePending
		case AgentClosed:
			return AgentRemoving
		default:
			return AgentDeleting
		}
	}
	if !remove && state.live() {
		return AgentClosing
	}
	return state
}

type sessionAction uint8

const (
	actionStart sessionAction = iota
	actionEdit
	actionDeliver
	actionPrepareChildren
	actionSubmit
	actionConfigure
	actionSchedule
	actionBackground
	actionStop
)

func (state AgentState) endedError() error {
	if state.Deleting() {
		return ErrAgentDeleted
	}
	if !state.live() {
		return ErrSessionClosed
	}
	return nil
}

func (state AgentState) admit(action sessionAction) error {
	if err := state.endedError(); err != nil {
		return err
	}
	switch {
	case state == AgentRetiring:
		return ErrBusy
	case action == actionSchedule:
		if state.busy() {
			return ErrBusy
		}
	case action == actionStop:
		if state != AgentRunning && state != AgentFailed {
			return ErrBusy
		}
	case action == actionStart || action == actionEdit || action == actionDeliver || action == actionPrepareChildren:
		if state.busy() {
			return ErrBusy
		}
		if state == AgentFailed {
			return ErrAgentFailed
		}
		if action == actionDeliver && state == AgentStopped {
			return ErrAgentStopped
		}
	case action == actionSubmit || action == actionConfigure:
		if state == AgentFailed {
			return ErrAgentFailed
		}
		if action == actionSubmit && (state == AgentStopping || state == AgentStopped) {
			return ErrAgentStopped
		}
	}
	return nil
}

func (a *Session) setStateLocked(state AgentState) {
	a.state, a.baseState = state, ""
}

// Enter and leave exclusive states with the agent lock held. Shutdown can
// replace an exclusive state while its operation is outside the lock.
func (a *Session) beginExclusiveLocked(state AgentState) {
	a.state, a.baseState = state, a.state
	a.runtime.notifyObservers()
}

func (a *Session) finishExclusiveLocked(state AgentState) {
	if a.state == state {
		a.setStateLocked(a.baseState)
		a.runtime.notifyObservers()
	}
}

func (a *Session) baseStateLocked() AgentState {
	if a.state.exclusive() {
		return a.baseState
	}
	return a.state
}

func (a *Session) failLocked() {
	if a.state.exclusive() {
		a.baseState = AgentFailed
	} else if a.state.live() && a.state != AgentRetiring {
		a.setStateLocked(AgentFailed)
	}
}

func (a *Session) busyLocked() bool {
	// A runtime error can fence a session while its active task unwinds.
	return a.state.busy() || a.activeTask != nil
}

func taskExitState(state AgentState, err error) AgentState {
	switch {
	case state == AgentFailed, errors.Is(err, ErrCheckpoint):
		return AgentFailed
	case state == AgentStopping, errors.Is(err, context.Canceled):
		return AgentStopped
	case err == nil, errors.Is(err, ErrModelCallLimit), errors.Is(err, ErrOutputLimit), errors.Is(err, ErrRefusal), errors.Is(err, ErrBlocked):
		return AgentIdle
	default:
		return AgentFailed
	}
}
