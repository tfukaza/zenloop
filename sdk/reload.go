package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"path/filepath"
	"strings"
)

// ReloadConfigCallback prepares a replacement patch for the invoking agent.
// It receives an owned snapshot and runs outside runtime locks.
type ReloadConfigCallback func(context.Context, *Agent) (AgentUpdate, error)
type reloadRequest struct{ skills, docs, config bool }

// ReloadSkills queues discovery of this agent's disk skills.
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
	current := a.Definition()
	patch := AgentUpdate{}
	if r.config && current.Callbacks.ReloadConfig != nil {
		var err error
		patch, err = current.Callbacks.ReloadConfig(ctx, a.Definition())
		if err != nil {
			return patch, err
		}
	}
	if r.skills {
		var retained []skill.Definition
		for _, s := range current.Skills {
			if s.Path == "" {
				retained = append(retained, s)
				continue
			}
			abs, err := a.session.files.Resolve(s.Path)
			if err != nil {
				return patch, err
			}
			root, _ := a.session.files.Resolve(".agents/skills")
			rel, err := filepath.Rel(root, abs)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				retained = append(retained, s)
			}
		}
		if patch.Skills != nil {
			retained = cloneSkills(*patch.Skills)
			for _, s := range current.Skills {
				if s.Instructions != "" {
					found := false
					for _, n := range retained {
						found = found || n.Name == s.Name
					}
					if !found {
						retained = append(retained, s)
					}
				}
			}
		}
		candidate := *current
		candidate.Skills = retained
		if err := a.prepareResources(ctx, &candidate); err != nil {
			return patch, err
		}
		patch.Skills = &candidate.Skills
		if patch.Capabilities.Skills == nil {
			patch.Capabilities.Skills = make(map[string]bool)
		}
		policy := current.Policy
		if patch.Policy != nil {
			policy = *patch.Policy
		}
		for _, s := range candidate.Skills {
			if _, set := patch.Capabilities.Skills[s.Name]; !set {
				if enabled, known := current.Capabilities.Skills[s.Name]; known {
					patch.Capabilities.Skills[s.Name] = enabled
				}
			}
			if !policy.Skills.permits(s.Name) || !a.configuration().ceiling.Skills.permits(s.Name) {
				patch.Capabilities.Skills[s.Name] = false
			}
		}

	}
	if r.docs && patch.Docs == nil {
		docs := current.Docs
		patch.Docs = &docs
	}
	if err := a.enrichSubagentPatch(ctx, &patch); err != nil {
		return patch, err
	}
	return patch, nil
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
