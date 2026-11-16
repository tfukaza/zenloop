package yaml

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/code"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/messaging"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// RefreshCatalogsTool returns an optional, foreground-only tool for any agent.
// It reads the session's fixed .agent directories and queues only catalog changes.
// Host model resolvers, connection overrides, and sandbox implementations are
// retained; maps and slices are copied. Root overrides and the root model are not inherited
// by newly loaded children. No files are read until the tool is called.
func RefreshCatalogsTool(cfg SessionConfig) tool.Tool {

	return refreshCatalogsTool{config: SessionConfig{
		ManageContext: cfg.ManageContext, CompactionLogger: cfg.CompactionLogger,
		Clients: cfg.Clients, Sandbox: cfg.Sandbox,
		ResolveModel: cfg.ResolveModel,
	}}
}

const (
	refreshCatalogsToolName        = "refresh_catalogs"
	refreshCatalogsToolDescription = "Refresh selected file-based catalogs."
)

type refreshCatalogsTool struct{ config SessionConfig }

func (refreshCatalogsTool) Run(tool.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("refresh_catalogs requires an invoking SDK agent")
}

func (refreshCatalogsTool) ConfigureDefinition(d *tool.Definition) {
	names := map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 1}, "uniqueItems": true}
	*d = tool.Definition{
		Name:        "refresh_catalogs",
		Description: "Refresh this agent's selected file-based subagents and skills by name from .agent/subagent/*.md and .agent/skills/*/SKILL.md. Omit a list to preserve it; [] clears it. Compiled subagents are preserved. Returns queued, not applied. Urgent changes apply after this tool batch; normal changes apply when you attempt task completion. An applied change produces a temporary catalog-update notice. Other settings and already-running agents are unchanged.",
		Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"subagents": names, "skills": names,
				"urgency": map[string]any{"type": "string", "enum": []string{"urgent", "normal"}, "description": "Defaults to normal."},
			},
			"anyOf":                []any{map[string]any{"required": []string{"subagents"}}, map[string]any{"required": []string{"skills"}}},
			"additionalProperties": false,
		},
		OutputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"status":  map[string]any{"type": "string", "enum": []string{"queued"}},
			"urgency": map[string]any{"type": "string", "enum": []string{"urgent", "normal"}},
		}, "required": []string{"status", "urgency"}, "additionalProperties": false},
	}
}

func (refreshCatalogsTool) RequiresForeground() bool { return true }

func (t refreshCatalogsTool) BindAgent(agent *sdk.Session) tool.Tool {
	return boundRefreshCatalogsTool{catalogs: t, agent: agent}
}

func validateCatalogNames(kind string, names *[]string) error {
	if names == nil {
		return nil
	}
	seen := make(map[string]bool, len(*names))
	for _, name := range *names {
		if strings.TrimSpace(name) == "" || seen[name] {
			return fmt.Errorf("%s names must be nonblank and unique", kind)
		}
		seen[name] = true
	}
	return nil
}

func (t refreshCatalogsTool) load(ctx tool.Context, current *sdk.Agent, selection catalogSelection) (sdk.AgentUpdate, error) {
	var patch sdk.AgentUpdate
	if ctx.Files == nil {
		return patch, errors.New("catalog refresh requires the session filesystem")
	}
	if err := validateCatalogNames("subagent", selection.Subagents); err != nil {
		return patch, err
	}
	if err := validateCatalogNames("skill", selection.Skills); err != nil {
		return patch, err
	}
	var skills map[string]skill.Definition
	if selection.Skills != nil && len(*selection.Skills) > 0 {
		var err error
		skills, err = discoverSkillIndex(ctx, ctx.Files)
		if err != nil {
			return patch, err
		}
	}
	if selection.Skills != nil {
		selected := make([]skill.Definition, 0, len(*selection.Skills))
		for _, name := range *selection.Skills {
			s, ok := skills[name]
			if !ok {
				return patch, fmt.Errorf("unknown skill %q", name)
			}
			selected = append(selected, s)
		}
		patch.Skills = &selected
		patch.Capabilities.Skills = make(map[string]bool, len(selected))
		for _, s := range selected {
			patch.Capabilities.Skills[s.Name] = true
		}
	}
	if selection.Subagents != nil {
		children, err := t.loadSubagents(ctx, current, *selection.Subagents, skills)
		if err != nil {
			return sdk.AgentUpdate{}, err
		}
		patch.Subagents = &children
		patch.PreserveSubagentSelections = true
		patch.Capabilities.Subagents = make(map[string]bool, len(children))
		for _, child := range children {
			if child.CatalogKey != "" {
				patch.Capabilities.Subagents[child.Name] = slices.Contains(*selection.Subagents, child.Name)
			}
		}
	}
	return patch, ctx.Err()
}

func (t refreshCatalogsTool) loadSubagents(ctx tool.Context, current *sdk.Agent, names []string, skills map[string]skill.Definition) ([]*sdk.Agent, error) {
	var compiled []*sdk.Agent
	for _, child := range current.Subagents {
		if child.CatalogKey == "" {
			if slices.Contains(names, child.Name) {
				return nil, fmt.Errorf("file subagent %q conflicts with a compiled subagent", child.Name)
			}
			compiled = append(compiled, child)
		}
	}
	if len(names) == 0 {
		return compiled, nil
	}
	document, err := loadConfig(ctx, ctx.Files, false)
	if err != nil {
		return nil, err
	}
	document.Skills = current.Skills
	if skills != nil {
		document.Skills = nil
		for _, name := range slices.Sorted(maps.Keys(skills)) {
			document.Skills = append(document.Skills, skills[name])
		}
	}
	cfg := t.config
	retained, err := code.RetainClients(current.Clients, cfg.Clients, document.Clients)
	if err != nil {
		return nil, err
	}
	if cfg.ResolveModel != nil {
		cfg.Model = current.Parameters.Model
	}
	cfg.RootOverrides = code.AgentConfigUpdate{Subagents: &names}
	cfg.Subagents = nil

	bound, err := bindDocument(ctx, cfg, document, ctx.Files.WorkingDir(), retained)
	if err != nil {
		return nil, err
	}
	return append(bound.Root.Subagents, compiled...), nil
}

const (
	boundRefreshCatalogsToolName        = "refresh_catalogs"
	boundRefreshCatalogsToolDescription = "Refresh catalogs for its invoking agent."
)

type boundRefreshCatalogsTool struct {
	catalogs refreshCatalogsTool
	agent    *sdk.Session
}

type catalogSelection struct {
	Subagents *[]string `json:"subagents"`
	Skills    *[]string `json:"skills"`
	Urgency   string    `json:"urgency"`
}

func (t boundRefreshCatalogsTool) Run(ctx tool.Context, selection catalogSelection) (json.RawMessage, error) {
	if selection.Subagents == nil && selection.Skills == nil {
		return nil, errors.New("select subagents or skills to refresh")
	}
	urgency := messaging.Normal
	switch selection.Urgency {
	case "", "normal":
		selection.Urgency = "normal"
	case "urgent":
		urgency = messaging.Urgent
	default:
		return nil, errors.New("urgency must be urgent or normal")
	}
	var current *sdk.Agent
	if selection.Subagents != nil {
		current = t.agent.Definition()
	}
	patch, err := t.catalogs.load(ctx, current, selection)
	if err != nil {
		return nil, err
	}
	if _, err := t.agent.Submit(ctx, sdk.Operation{Update: &patch, Urgency: urgency, NotifyOnError: true}); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]string{"status": "queued", "urgency": selection.Urgency})
}

func (t boundRefreshCatalogsTool) ConfigureDefinition(d *tool.Definition) {
	t.catalogs.ConfigureDefinition(d)
}
