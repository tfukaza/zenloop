package sdk

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/tfukaza/zenloop/sdk/internal/resources"
	"github.com/tfukaza/zenloop/sdk/internal/view"
	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func (s *sessionRuntime) reserveDefinitionPaths(root *preparedDefinition) {
	var paths []view.WorkspacePath
	seen := make(map[*preparedDefinition]bool)
	var visit func(*preparedDefinition)
	visit = func(d *preparedDefinition) {
		if seen[d] {
			return
		}
		seen[d] = true
		for _, path := range []string{d.sourcePath, d.sourceTarget} {
			if path != "" {
				paths = append(paths, view.WorkspacePath{Path: path})
			}
		}
		for _, path := range d.hostInputs {
			paths = append(paths, view.WorkspacePath{Path: path, HostOnly: true})
		}
		for _, def := range d.catalogSkills {
			if def.Path != "" {
				paths = append(paths, view.WorkspacePath{Path: def.SourceDirectory(), Tree: true})
			}
		}
		for _, child := range d.catalogSubagents {
			visit(child)
		}
	}
	visit(root)
	s.managedPaths.Reserve(paths...)
}

func (a *Session) filesForDefinition(d *preparedDefinition) *workspace.FS {
	files := a.runtime.files
	if files == nil {
		return nil
	}
	a.runtime.reserveDefinitionPaths(d)
	read := map[view.WorkspacePath]bool{{Path: d.sourcePath}: true, {Path: d.sourceTarget}: true}
	for _, child := range d.subagents {
		read[view.WorkspacePath{Path: child.sourcePath}] = true
		read[view.WorkspacePath{Path: child.sourceTarget}] = true
	}
	for _, def := range d.skills {
		if def.Path != "" {
			read[view.WorkspacePath{Path: def.SourceDirectory(), Tree: true}] = true
		}
	}
	return a.views.Workspace.Files(files, &a.runtime.managedPaths, read, d.resources.Version())
}

func (a *Session) resourceCatalog(ctx context.Context, d *preparedDefinition) (*resource.FS, error) {
	return a.refreshResources(ctx, d, nil, true, true)
}

func (a *Session) refreshResources(ctx context.Context, d *preparedDefinition, previous *resource.FS, skills, docs bool) (*resource.FS, error) {
	return resources.Mount(ctx, a.runtime.files, a.runtime.docsRoot, d.skills, d.docs, previous, skills, docs)
}

func (a *Session) initializeResources(ctx context.Context) error {
	base := a.configuration.baseline
	next := *base
	resources, err := a.resourceCatalog(ctx, &next)
	if err != nil {
		return err
	}
	next.resources = resources
	cloneDefinitionEdges(base, &next)
	a.runtime.reserveDefinitionPaths(&next)
	a.configuration.baseline = &next
	return nil
}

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
			patch, err := current.Callbacks.ReloadConfig(ctx, current)
			if err != nil {
				return AgentUpdate{}, err
			}
			return snapshotUpdate(ctx, patch, current.Parameters)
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

func (t reloadTool) RequiresForeground() bool { return true }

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
