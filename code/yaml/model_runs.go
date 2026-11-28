package yaml

import (
	"context"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/workflow"
	"maps"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/sdk"
)

// PreparedRun holds a host-approved composition and its startup configuration.
type PreparedRun struct {
	document code.Config
	source   definitionSource
	program  *workflow.Program
	members  []sdk.SpawnRequest
}

// LoadModelRuns reads and compiles the host-approved targets without opening resources.
func LoadModelRuns(ctx context.Context, cfg SessionConfig) (map[code.ModelRunRole][]string, map[string]*PreparedRun, error) {
	files, err := openWorkspace(cfg.WorkingDir, cfg.RootedWorkspace)
	if err != nil {
		return nil, nil, err
	}
	defer files.Close()
	catalog := newDefinitionCatalog(files)
	document, err := loadWithCatalog(ctx, files, catalog)
	grants := document.Session.ModelRuns
	if err != nil {
		return nil, nil, err
	}
	names := slices.Clone(grants.Root)
	for _, name := range slices.Sorted(maps.Keys(grants.Agents)) {
		if _, ok := document.Agents[name]; !ok {
			return nil, nil, fmt.Errorf("model run grant uses unknown agent %q", name)
		}
		names = append(names, grants.Agents[name]...)
	}
	if len(names) != 0 {
		if err := catalog.addGroup(ctx, ".zenloop/team", "Team"); err != nil {
			return nil, nil, err
		}
	}
	if slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, "workflow:") }) {
		if err := catalog.addGroup(ctx, ".zenloop/workflows", "Workflow"); err != nil {
			return nil, nil, err
		}
	}
	targets := make(map[string]*PreparedRun)
	for _, name := range names {
		if targets[name] != nil {
			continue
		}
		target := &PreparedRun{document: document, source: definitionSource{Pinned: true}}
		target.document.Agents = maps.Clone(document.Agents)
		kind, key, _ := strings.Cut(name, ":")
		switch kind {
		case "team":
			file := catalog.named[name]
			if file == nil {
				return nil, nil, fmt.Errorf("unknown model run target %q", name)
			}
			target.source.Team = key
			target.members, err = bindTeam(ctx, catalog, &target.document, file)
		case "workflow":
			target.source.Workflow = key
			target.program, err = compileLoadedWorkflow(ctx, catalog, &target.document, key, "")
		default:
			err = fmt.Errorf("model run target %q must name a team or workflow", name)
		}
		if err != nil {
			return nil, nil, err
		}
		targets[name] = target
	}
	if err := resolveModelOptions(&document, cfg.Clients); err != nil {
		return nil, nil, err
	}
	approved := make(map[code.ModelRunRole][]string)
	root, err := document.ModelRunRole(code.ModelRunRole{})
	if err != nil {
		return nil, nil, err
	}
	approved[root] = grants.Root
	for name, targets := range grants.Agents {
		role, err := document.ModelRunRole(code.ModelRunRole{Agent: name})
		if err != nil {
			return nil, nil, err
		}
		approved[role] = targets
	}
	return approved, targets, nil
}

// DefinitionInputs returns the trusted files used by this approved run.
func (p *PreparedRun) DefinitionInputs() []string {
	paths := slices.Clone(p.document.HostInputs)
	if p.document.RootSource != "" {
		paths = append(paths, p.document.RootSource, p.document.SourceTargets[p.document.RootSource])
	}
	for _, path := range p.document.AgentSources {
		paths = append(paths, path, p.document.SourceTargets[path])
	}
	return slices.DeleteFunc(paths, func(path string) bool { return path == "" })
}
