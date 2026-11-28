package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// ReloadConfigCallback prepares a replacement patch for the invoking agent.
// It receives an owned snapshot and runs outside runtime locks.
type ReloadConfigCallback func(context.Context, *Agent) (AgentUpdate, error)
type reloadRequest struct{ skills, docs, config bool }

// ReloadSkills queues a resource refresh for this agent's assigned skills.
func (a *Session) ReloadSkills(ctx context.Context) (*OperationHandle, error) {
	return a.Submit(ctx, Operation{reload: &reloadRequest{skills: true}})
}

// ReloadDocs queues discovery of this agent's disk documentation.
func (a *Session) ReloadDocs(ctx context.Context) (*OperationHandle, error) {
	return a.Submit(ctx, Operation{reload: &reloadRequest{docs: true}})
}

// Reload queues an atomic configuration and resource reload for this agent.
func (a *Session) Reload(ctx context.Context) (*OperationHandle, error) {
	return a.Submit(ctx, Operation{reload: &reloadRequest{skills: true, docs: true, config: true}})
}

func (a *Session) reloadPatch(ctx context.Context, r reloadRequest) (AgentUpdate, error) {
	if r.config {
		current := a.Definition()
		if current.Callbacks.ReloadConfig != nil {
			return current.Callbacks.ReloadConfig(ctx, current)
		}
	}
	return AgentUpdate{}, nil
}

// ReloadSkillsTool returns the optional per-agent skills reload tool.
func ReloadSkillsTool() tool.Tool { return reloadTool{kind: "reload_skills"} }

// ReloadDocsTool returns the optional per-agent docs reload tool.
func ReloadDocsTool() tool.Tool { return reloadTool{kind: "reload_docs"} }

// ReloadTool returns the optional per-agent configuration reload tool.
func ReloadTool() tool.Tool { return reloadTool{kind: "reload"} }

type reloadTool struct {
	kind  string
	agent *Session
}

func (t reloadTool) Definition() tool.Definition {
	return tool.Definition{Name: t.kind, Description: "Queue a reload for this agent at the next safe turn boundary.", Parameters: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}, OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"status": map[string]any{"const": "queued"}}, "required": []any{"status"}, "additionalProperties": false}}
}
func (t reloadTool) RequiresForeground() bool       { return true }
func (t reloadTool) BindAgent(a *Session) tool.Tool { t.agent = a; return t }
func (t reloadTool) Execute(c tool.Context, raw json.RawMessage) (tool.Result, error) {
	data, err := t.executeObject(c, raw)
	return tool.Result{Data: data}, err
}
func (t reloadTool) executeObject(c tool.Context, raw json.RawMessage) (json.RawMessage, error) {
	var in struct{}
	if err := tool.DecodeArguments(raw, &in); err != nil {
		return nil, err
	}
	if t.agent == nil {
		return nil, fmt.Errorf("reload requires an agent")
	}
	r := &reloadRequest{skills: t.kind != "reload_docs", docs: t.kind != "reload_skills", config: t.kind == "reload"}
	if _, err := t.agent.Submit(c, Operation{reload: r, NotifyOnError: true}); err != nil {
		return nil, err
	}
	return json.RawMessage(`{"status":"queued"}`), nil
}
