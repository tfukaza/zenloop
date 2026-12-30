package skill

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

const (
	LoadSkillName        = "load_skill"
	LoadSkillDescription = "List selected skills when name is omitted, or load instructions, resource paths, and compiled script schemas by name. Read references lazily through skills://. Disk skills include their OS directory for CLI scripts. Compiled scripts require the explicitly enabled run_skill_script tool. Loading does not execute scripts or grant permissions."
)

type LoadSkill struct {
	Catalog  *Catalog
	MaxBytes int64
}

// LoadSkillInput identifies the skill to load.
type LoadSkillInput struct {
	Name string `json:"name,omitempty"`
}

// LoadResult contains the loaded skill instructions and directory.
type LoadResult struct {
	Name         string `json:"name"`
	Directory    string `json:"directory"`
	Instructions string `json:"instructions"`
}

func (l LoadSkill) Run(ctx tool.Context, args LoadSkillInput) (json.RawMessage, error) {
	if l.Catalog == nil {
		return nil, fmt.Errorf("skill catalog is required")
	}
	if args.Name == "" {
		type entry struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		items := make([]entry, 0, len(l.Catalog.skills))
		for _, skill := range l.Catalog.skills {
			items = append(items, entry{Name: skill.Name, Description: skill.Description})
		}
		return json.Marshal(struct {
			Skills []entry `json:"skills"`
		}{items})
	}
	s, ok := l.Catalog.byName[args.Name]
	if !ok {
		return nil, fmt.Errorf("unknown skill %q", args.Name)
	}
	limit := l.MaxBytes
	if limit == 0 {
		limit = DefaultMaxSkillBytes
	}
	if limit < 1 || limit == math.MaxInt64 {
		return nil, fmt.Errorf("invalid skill read limit")
	}
	resolver := ctx.Resources
	if resolver == nil {
		resolver = resource.New()
		if err := Mount(ctx, resolver, s.Definition); err != nil {
			return nil, err
		}
	}
	prefix := resource.SkillsNamespace + s.Name
	uri := prefix + "/" + skillFile
	body, err := resolver.ReadText(ctx, uri, limit)
	if err != nil {
		return nil, fmt.Errorf("skill %q: %w", s.Name, err)
	}
	paths, err := resolver.Paths(prefix, true)
	if err != nil {
		return nil, err
	}
	out := LoadResult{Name: s.Name, Instructions: body}
	if s.Path != "" {
		out.Directory = s.SourceDirectory()
	}
	var scripts []map[string]any
	for _, t := range s.Scripts {
		d := t.Definition()
		d.Description, err = tool.ResolveDescription(tool.DescriptionContext{Context: ctx.Context, Agent: ctx.Agent, AllowTool: ctx.AllowTool}, t)
		if errors.Is(err, tool.ErrToolHidden) {
			continue
		}
		if err != nil {
			return nil, err
		}
		options := tool.Execution(t)
		mode := "foreground_only"
		if options.Mode == tool.BackgroundOnly {
			mode = "background_only"
		} else if options.Mode == tool.ModelChoice {
			mode = "model_choice"
		}
		lifetime := "session"
		if options.Lifetime == work.TaskLifetime {
			lifetime = "task"
		}
		policy := map[string]any{"mode": mode, "lifetime": lifetime, "timeout": options.Timeout.String()}
		scripts = append(scripts, map[string]any{"name": d.Name, "description": d.Description, "parameters": d.Parameters, "output_schema": d.OutputSchema, "execution": policy})
	}
	const maxPaths = 1000
	return json.Marshal(struct {
		LoadResult
		URI       string           `json:"uri"`
		Paths     []string         `json:"paths"`
		Scripts   []map[string]any `json:"scripts"`
		Truncated bool             `json:"truncated"`
	}{out, uri, paths[:min(len(paths), maxPaths)], scripts, len(paths) > maxPaths})
}

// ConfigureDefinition removes the empty required list that the generator emits for
// an input without required fields; the published parameters omit it. It also
// declares the output, which is either a loaded skill or the catalog listing and
// carries free-form script definitions, shapes the generator cannot derive.
func (LoadSkill) ConfigureDefinition(d *tool.Definition) {
	delete(d.Parameters, "required")
	named := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"name": map[string]any{"type": "string"}, "directory": map[string]any{"type": "string"}, "instructions": map[string]any{"type": "string"}, "uri": map[string]any{"type": "string"}, "paths": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, "scripts": map[string]any{"type": []any{"array", "null"}, "items": map[string]any{"type": "object"}}, "truncated": map[string]any{"type": "boolean"}}, "required": []any{"name", "directory", "instructions", "uri", "paths", "scripts", "truncated"}}
	catalog := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"skills"}, "properties": map[string]any{
		"skills": map[string]any{"type": "array", "items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"name", "description"}, "properties": map[string]any{
			"name": map[string]any{"type": "string"}, "description": map[string]any{"type": "string"},
		}}},
	}}
	d.OutputSchema = map[string]any{"type": "object", "oneOf": []any{named, catalog}}
}

//go:generate go run github.com/tfukaza/zenloop/sdk/cmd/zenloop-toolgen .
