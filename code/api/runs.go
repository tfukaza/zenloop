package api

import (
	"bytes"
	"encoding/json"
)

// RunRequest selects one definition and supplies an assignment and named inputs.
type RunRequest struct {
	Agent      string         `json:"agent,omitempty"`
	Team       string         `json:"team,omitempty"`
	Workflow   string         `json:"workflow,omitempty"`
	File       string         `json:"file,omitempty"`
	Assignment string         `json:"assignment,omitempty"`
	Inputs     map[string]any `json:"inputs,omitempty"`
}

// UnmarshalJSON preserves JSON numbers in named inputs.
func (r *RunRequest) UnmarshalJSON(raw []byte) error {
	type plain RunRequest
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	d.DisallowUnknownFields()
	*r = RunRequest{}
	return d.Decode((*plain)(r))
}

// RunStatus is the lifecycle of a declarative execution.
type RunStatus string

const (
	RunRunning      RunStatus = "running"
	RunSucceeded    RunStatus = "succeeded"
	RunUnsuccessful RunStatus = "unsuccessful"
	RunFailed       RunStatus = "failed"
	RunCanceled     RunStatus = "canceled"
	RunInterrupted  RunStatus = "interrupted"
)

// Terminal reports whether a run has settled.
func (s RunStatus) Terminal() bool { return s != "" && s != RunRunning }

// RunStep identifies an execution, including its enclosing block and iteration.
type RunStep struct {
	Path     string          `json:"path"`
	Status   RunStatus       `json:"status"`
	AgentIDs []string        `json:"agent_ids,omitempty"`
	TaskIDs  []string        `json:"task_ids,omitempty"`
	Result   json.RawMessage `json:"result,omitempty"`
	Error    string          `json:"error,omitempty"`
}

// RunCaller identifies the model invocation that admitted a run.
type RunCaller struct {
	SessionID string `json:"session_id"`
	AgentID   string `json:"agent_id"`
	CallID    string `json:"call_id"`
}

// Run is a committed run projection. Its session retains conversations.
type Run struct {
	Caller    *RunCaller      `json:"caller,omitempty"`
	ID        string          `json:"id"`
	SessionID string          `json:"session_id,omitempty"`
	Request   RunRequest      `json:"request"`
	Status    RunStatus       `json:"status"`
	Steps     []RunStep       `json:"steps,omitempty"`
	Text      string          `json:"text"`
	Output    json.RawMessage `json:"output,omitempty"`
	Error     string          `json:"error,omitempty"`
}
