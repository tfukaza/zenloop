package sdk

import (
	"context"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"io/fs"
	"os"
	"path/filepath"
)

// prepareResources discovers the invoking agent's catalog without changing recipes.
func (a *Session) prepareResources(ctx context.Context, d *Agent) error {
	discovered, err := skill.Discover(ctx, a.session.files, ".agents/skills")
	if err != nil {
		return err
	}
	return a.mergeDiscoveredSkills(d, discovered)
}
func (a *Session) mergeDiscoveredSkills(d *Agent, discovered []skill.Definition) error {
	byName := make(map[string]skill.Definition)
	for _, s := range d.Skills {
		byName[s.Name] = s
	}
	for _, s := range discovered {
		if old, ok := byName[s.Name]; ok {
			oldPath, _ := a.session.files.Resolve(old.Path)
			newPath, _ := a.session.files.Resolve(s.Path)
			same := old.Path != "" && filepath.Clean(oldPath) == filepath.Clean(newPath)
			if !same && old.Path != "" {
				oldInfo, e1 := os.Stat(oldPath)
				newInfo, e2 := os.Stat(newPath)
				same = e1 == nil && e2 == nil && os.SameFile(oldInfo, newInfo)
			}
			if !same {
				return fmt.Errorf("duplicate skill %q", s.Name)
			}
			for i := range d.Skills {
				if d.Skills[i].Name == s.Name {
					d.Skills[i].Path = s.Path
				}
			}
			continue
		}
		d.Skills = append(d.Skills, s)
		byName[s.Name] = s
	}
	return nil
}

func (a *Session) resourceCatalog(ctx context.Context, d *preparedDefinition) (*resource.FS, error) {
	return a.refreshResources(ctx, d, nil, true, true)
}
func (a *Session) refreshResources(ctx context.Context, d *preparedDefinition, previous *resource.FS, skills, docs bool) (*resource.FS, error) {
	r := resource.NewWorkspace(a.session.files)
	defer r.Seal()
	if !skills {
		r.CopyNamespace(previous, "skills://")
	} else {
		for _, s := range d.skills {
			if err := skill.Mount(tool.Context{Context: ctx, Files: a.session.files}, r, s); err != nil {
				return nil, err
			}
		}
	}
	if !docs {
		r.CopyNamespace(previous, "docs://")
		return r, nil
	}
	if err := r.Mount(ctx, "docs://", d.docs); err != nil {
		return nil, err
	}
	dir, err := a.session.files.Resolve(".zenloop/docs")
	if err != nil {
		return nil, err
	}
	err = r.Mount(ctx, "docs://", resource.Disk(dir))
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	return r, nil
}

// RunSkillScriptTool returns the optional compiled-script dispatcher.
func RunSkillScriptTool() tool.Tool { return skill.Dispatcher{} }

func (a *Session) initializeResources(ctx context.Context) error {
	recipe := a.preparedDefinition.catalogDefinition()
	if err := a.prepareResources(ctx, recipe); err != nil {
		return err
	}
	next, err := prepareDefinitionsWithPolicy(ctx, recipe, a.preparedDefinition.ceiling)
	if err != nil {
		return err
	}
	next.resources, err = a.resourceCatalog(ctx, next)
	if err != nil {
		return err
	}
	a.preparedDefinition = next
	return nil
}

func (a *Session) discoveredRecipe(ctx context.Context, setup *Agent) (*Agent, error) {
	seen := make(map[*Agent]*Agent)
	var copyGraph func(*Agent) *Agent
	copyGraph = func(source *Agent) *Agent {
		if source == nil {
			return nil
		}
		if v := seen[source]; v != nil {
			return v
		}
		v := *source
		seen[source] = &v
		v.Skills = append([]skill.Definition(nil), source.Skills...)
		v.Subagents = nil
		for _, child := range source.Subagents {
			v.Subagents = append(v.Subagents, copyGraph(child))
		}
		return &v
	}
	recipe := copyGraph(setup)
	discovered, err := skill.Discover(ctx, a.session.files, ".agents/skills")
	if err != nil {
		return nil, err
	}
	for _, node := range seen {
		if err := a.mergeDiscoveredSkills(node, discovered); err != nil {
			return nil, err
		}
	}

	return recipe, nil
}

func (a *Session) enrichSubagentPatch(ctx context.Context, patch *AgentUpdate) error {
	if patch.Subagents == nil {
		return nil
	}
	recipe, err := a.discoveredRecipe(ctx, &Agent{Parameters: a.Parameters(), Subagents: *patch.Subagents})
	if err != nil {
		return err
	}
	patch.Subagents = &recipe.Subagents
	return nil
}
