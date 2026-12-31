// Package lifecycle owns the agent state machine.
package lifecycle

import "github.com/tfukaza/zenloop/sdk/work"

const (
	StatusUnassigned = "unassigned"
	StatusIdle       = "idle"
	StatusRunning    = "running"
	StatusStopping   = "stopping"
	StatusStopped    = "stopped"
	StatusFailed     = "failed"
	StatusClosing    = "closing"
	StatusClosed     = "closed"
	StatusDeleting   = "deleting"
	StatusDeleted    = "deleted"
)

// State is the lifecycle state. Transitions that change tree membership
// also take the runtime lock first.
type State uint8

const (
	Unassigned State = iota
	Open
	Stopping
	Stopped
	Failed
	Retiring
	Closing
	Closed
	ClosingWithDeletePending
	Deleting
	Removing
	Deleted
)

func (state State) Live() bool { return state < Closing }

func (state State) Deleting() bool { return state >= ClosingWithDeletePending }

func (state State) Ending() bool {
	return state == Closing || state.Deleting() && state != Deleted
}

func (state State) Status(task work.Status) string {
	switch state {
	case Unassigned:
		return StatusUnassigned
	case Open:
		if task == work.Running {
			return StatusRunning
		}
		return StatusIdle
	case Retiring:
		switch task {
		case work.Failed:
			return StatusFailed
		case work.Canceled:
			return StatusStopped
		default:
			return StatusIdle
		}
	case Stopping:
		return StatusStopping
	case Stopped:
		return StatusStopped
	case Failed:
		return StatusFailed
	case Closing:
		return StatusClosing
	case Closed:
		return StatusClosed
	case ClosingWithDeletePending, Deleting, Removing:
		return StatusDeleting
	case Deleted:
		return StatusDeleted
	default:
		panic("invalid agent state")
	}
}

// FailedState records failure while the agent still accepts transitions.
func (state State) FailedState() State {
	if state.Live() && state != Retiring {
		return Failed
	}
	return state
}

// AfterRun projects the outcome even when shutdown owns the live state.
func (state State) AfterRun(err error, canceled bool) State {
	switch {
	case state == Failed || err != nil && !canceled:
		return Failed
	case state == Stopping || canceled:
		return Stopped
	default:
		return Open
	}
}
