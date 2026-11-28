// Package api defines the coding-worker protocol.
package api

import "encoding/json"
import "github.com/tfukaza/zenloop/sdk/model"

// Version is the worker handshake version.
const Version = 2

// Prefix is the HTTP route prefix for this version.
const Prefix = "/api/v2"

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
	ID      string          `json:"id"`
	Kind    string          `json:"kind,omitempty"`
	Message json.RawMessage `json:"message"`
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
	Inbox          string `json:"inbox"`
	ResidencyError string `json:"residency_error,omitempty"`
}

// Definition describes a named project agent, team, or workflow.
type Definition struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Path        string `json:"path"`
}
