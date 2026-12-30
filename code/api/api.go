// Package api defines the coding-worker protocol.
package api

import (
	"bytes"
	"encoding/json"

	"github.com/tfukaza/zenloop/sdk/model"
)

// Version is the worker handshake version.
const Version = 1

// Prefix is the HTTP route prefix for this version.
const Prefix = "/api/v1"

type Startup struct {
	Token string `json:"token"`
}
type Ready struct {
	Version int    `json:"version"`
	URL     string `json:"url"`
}
type Error struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}
type MessageInput struct {
	Content []model.ContentPart `json:"content,omitempty"`
	Text    string              `json:"text"`
	Urgency string              `json:"urgency,omitempty"`
}
type Agent struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	ParentID       string `json:"parent_id,omitempty"`
	Status         string `json:"status"`
	Residency      string `json:"residency,omitempty"`
	ResidencyError string `json:"residency_error,omitempty"`
	ActiveTaskID   string `json:"active_task_id,omitempty"`
	Model          string `json:"model"`
}
type Task struct {
	ID      string `json:"id"`
	AgentID string `json:"agent_id"`
	Status  string `json:"status"`
}
type Work struct {
	ID               string          `json:"id"`
	Kind             string          `json:"kind"`
	Name             string          `json:"name"`
	AgentID          string          `json:"agent_id"`
	InvokedByAgentID string          `json:"invoked_by_agent_id"`
	Status           string          `json:"status"`
	Output           json.RawMessage `json:"output,omitempty"`
	Error            string          `json:"error,omitempty"`
}
type Session struct {
	ID          string  `json:"id"`
	RootAgentID string  `json:"root_agent_id"`
	Closed      bool    `json:"closed"`
	Residency   string  `json:"residency"`
	Agents      []Agent `json:"agents"`
	Tasks       []Task  `json:"tasks"`
	Background  []Work  `json:"background"`
}
type ContextMessage struct {
	ID      string               `json:"id"`
	Kind    string               `json:"kind,omitempty"`
	Message json.RawMessage      `json:"message"`
	Runtime RuntimeContextRecord `json:"runtime,omitzero"`
}

// RuntimeContextRecord carries metadata for a catalog revision or task continuation.
type RuntimeContextRecord struct {
	Key       string `json:"key,omitempty"`
	Revision  uint64 `json:"revision,omitempty"`
	Removed   bool   `json:"removed,omitempty"`
	TaskID    string `json:"task_id,omitempty"`
	ModelCall int    `json:"model_call,omitempty"`
}
type QueuedMessage struct {
	Content []model.ContentPart `json:"content,omitempty"`
	ID      string              `json:"id"`
	Text    string              `json:"text"`
	Urgency string              `json:"urgency"`
}
type AgentDetail struct {
	Agent               Agent            `json:"agent"`
	Messages            []ContextMessage `json:"messages"`
	QueuedMessages      []QueuedMessage  `json:"queued_messages"`
	InterruptedMessages []QueuedMessage  `json:"interrupted_messages,omitempty"`
}
type Receipt struct {
	OperationID string        `json:"operation_id"`
	Status      string        `json:"status"`
	TaskID      string        `json:"task_id,omitempty"`
	Error       string        `json:"error,omitempty"`
	Input       *MessageInput `json:"input,omitempty"`
}
type Started struct {
	TaskID string `json:"task_id"`
}
type Changed struct {
	SessionID string `json:"session_id"`
}

// ProjectAgent is metadata for an agent registered with the project backend.
type ProjectAgent struct {
	ID             string `json:"id"`
	SessionID      string `json:"session_id"`
	ParentID       string `json:"parent_id,omitempty"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	Status         string `json:"status"`
	Residency      string `json:"residency"`
	ResidencyError string `json:"residency_error,omitempty"`
}

// Definition describes a named project agent, team, or workflow.
type Definition struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Path        string `json:"path"`
}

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

// CredentialStatus describes availability without reading a credential value.
type CredentialStatus struct {
	Client    string `json:"client"`
	Provider  string `json:"provider"`
	Source    string `json:"source"`
	Route     string `json:"route,omitempty"`
	Auth      string `json:"auth,omitempty"`
	Reference string `json:"reference,omitempty"`
	State     string `json:"state"`
}

// ModelChoice identifies a model declared by the project.
type ModelChoice struct {
	Definition string `json:"definition"`
	Model      string `json:"model"`
	Client     string `json:"client,omitempty"`
	Provider   string `json:"provider,omitempty"`
}

// ProjectSettings describes the current project configuration.
type ProjectSettings struct {
	ToolPlacement          ToolPlacement      `json:"tool_placement"`
	Models                 []ModelChoice      `json:"models"`
	Credentials            []CredentialStatus `json:"credentials"`
	IdleHibernateAfter     string             `json:"idle_hibernate_after"`
	DisableIdleWakeup      bool               `json:"disable_idle_wakeup"`
	MaxPendingOperations   int                `json:"max_pending_operations,omitempty"`
	MaxPendingBytes        int                `json:"max_pending_bytes,omitempty"`
	OperationBatchSize     int                `json:"operation_batch_size,omitempty"`
	MaxBackgroundTools     int                `json:"max_background_tools,omitempty"`
	MaxActiveSubagentTasks int                `json:"max_active_subagent_tasks,omitempty"`
}

// AgentSettings describes the last committed settings of one agent.
type AgentSettings struct {
	ToolPlacement      ToolPlacement `json:"tool_placement"`
	SessionID          string        `json:"session_id"`
	AgentID            string        `json:"agent_id"`
	Model              string        `json:"model"`
	Client             string        `json:"client,omitempty"`
	Provider           string        `json:"provider,omitempty"`
	Images             bool          `json:"images"`
	MaxOutputTokens    int           `json:"max_output_tokens"`
	MaxModelCalls      int           `json:"max_model_calls"`
	MaxConcurrentTools int           `json:"max_concurrent_tools"`
	ModelTimeout       string        `json:"model_timeout"`
	ToolTimeout        string        `json:"tool_timeout"`
	Pinned             bool          `json:"pinned"`
}

// ToolPlacement describes effective tool execution for a project or saved agent.
type ToolPlacement struct {
	Mode           string `json:"mode"`
	ImageID        string `json:"image_id,omitempty"`
	OwnerSessionID string `json:"owner_session_id,omitempty"`
}
