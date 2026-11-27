---
layout: ../../../../layouts/Docs.astro
title: "code/api API"
---

# code/api API


Import `github.com/tfukaza/zenloop/code/api`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/code/api)

```go
package api // import "github.com/tfukaza/zenloop/code/api"

Package api defines the version-one coding-worker display protocol.

CONSTANTS

const Version = 1

TYPES

type Agent struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	ParentID     string `json:"parent_id,omitempty"`
	Status       string `json:"status"`
	ActiveTaskID string `json:"active_task_id,omitempty"`
	Model        string `json:"model"`
}

type AgentDetail struct {
	Agent          Agent            `json:"agent"`
	Messages       []ContextMessage `json:"messages"`
	QueuedMessages []QueuedMessage  `json:"queued_messages"`
}

type Changed struct {
	SessionID string `json:"session_id"`
}

type ContextMessage struct {
	ID      string          `json:"id"`
	Kind    string          `json:"kind,omitempty"`
	Message json.RawMessage `json:"message"`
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

type QueuedMessage struct {
	Content []model.ContentPart `json:"content,omitempty"`
	ID      string              `json:"id"`
	Text    string              `json:"text"`
	Urgency string              `json:"urgency"`
}

type Ready struct {
	Version int    `json:"version"`
	URL     string `json:"url"`
}

type Receipt struct {
	OperationID string `json:"operation_id"`
	Status      string `json:"status"`
	TaskID      string `json:"task_id,omitempty"`
	Error       string `json:"error,omitempty"`
}

type Session struct {
	ID          string  `json:"id"`
	RootAgentID string  `json:"root_agent_id"`
	Closed      bool    `json:"closed"`
	Agents      []Agent `json:"agents"`
	Tasks       []Task  `json:"tasks"`
	Background  []Work  `json:"background"`
}

type Started struct {
	TaskID string `json:"task_id"`
}

type Startup struct {
	Token string `json:"token"`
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
```
