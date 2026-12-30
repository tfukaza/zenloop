package sdk

import (
	"github.com/tfukaza/zenloop/sdk/agentctx"
)

type AgentStatus string

const (
	AgentDeleting AgentStatus = "deleting"
	AgentDeleted  AgentStatus = "deleted"
	AgentIdle     AgentStatus = "idle"
	AgentRunning  AgentStatus = "running"
	AgentFailed   AgentStatus = "failed"
	AgentStopped  AgentStatus = "stopped"
)

type AgentSnapshot struct {
	ID             string
	SessionID      string
	ParentID       string // Empty for the root.
	Name           string
	Description    string
	Parameters     agentctx.AgentParameters
	Subagents      []agentctx.SubagentInfo
	Status         AgentStatus
	ActiveTaskID   string
	TaskCount      int
	Hibernated     bool
	ResidencyError string
}

func (a *Session) Snapshot() AgentSnapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	status, taskID := a.agentStatusLocked()
	snapshot := AgentSnapshot{
		ParentID: a.parentID, ID: a.id, SessionID: a.session.id, Name: a.name, Description: a.description,
		Parameters: a.parameters.Clone(), Subagents: subagentInfos(a.preparedDefinition),
		Status: status, ActiveTaskID: taskID, TaskCount: len(a.tasks), Hibernated: a.sleeping,
	}
	if a.residencyErr != nil {
		snapshot.ResidencyError = a.residencyErr.Error()
	}
	return snapshot
}

func (a *Session) agentStatusLocked() (AgentStatus, string) {
	var taskID string
	if a.active != nil {
		taskID = a.active.id
	}
	if a.teardown.Deleting() {
		select {
		case <-a.teardown.Deleted():
			return AgentDeleted, taskID
		default:
			return AgentDeleting, taskID
		}
	}
	switch {
	case a.active != nil:
		return AgentRunning, taskID
	case a.failed:
		return AgentFailed, ""
	case a.suppressResume:
		return AgentStopped, ""
	default:
		return AgentIdle, ""
	}
}
