package yaml

import (
	"context"
	"fmt"
	"github.com/tfukaza/zenloop/sdk"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"github.com/tfukaza/zenloop/sdk/workflow"
	"maps"
	"slices"

	"github.com/tfukaza/zenloop/code"
)

func compileWorkflow(ctx context.Context, catalog *definitionCatalog, doc *code.Config, name, path string) (*workflow.Program, error) {
	if path != "" {
		selected, err := catalog.read(ctx, path)
		if err != nil || selected.flow == nil {
			return nil, err
		}
	}
	if err := catalog.addGroup(ctx, ".zenloop/team", "Team"); err != nil {
		return nil, err
	}
	if err := catalog.addGroup(ctx, ".zenloop/workflows", "Workflow"); err != nil {
		return nil, err
	}
	return compileLoadedWorkflow(ctx, catalog, doc, name, path)
}

func compileLoadedWorkflow(ctx context.Context, catalog *definitionCatalog, doc *code.Config, name, path string) (*workflow.Program, error) {
	var err error
	root := catalog.named["workflow:"+name]
	if path != "" {
		root, err = catalog.read(ctx, path)
		if err != nil {
			return nil, err
		}
		if root.flow == nil {
			return nil, nil
		}
	}
	if root == nil {
		return nil, fmt.Errorf("unknown workflow %q", name)
	}
	doc.AgentSources = maps.Clone(doc.AgentSources)
	doc.SourceTargets = maps.Clone(doc.SourceTargets)
	if doc.AgentSources == nil {
		doc.AgentSources = make(map[string]string)
	}
	doc.Root.Capabilities.Subagents = maps.Clone(doc.Root.Capabilities.Subagents)
	sources := map[string]*definitionFile{root.Path: root}
	program, err := workflow.Compile(ctx, root.Path, *root.flow, func(ctx context.Context, source, ref string) (string, workflow.RunTarget, error) {
		file, err := catalog.resolve(ctx, sources[source], ref)
		if err != nil {
			return "", workflow.RunTarget{}, err
		}
		sources[file.Path] = file
		if file.flow != nil {
			return file.Path, workflow.RunTarget{Workflow: file.flow}, nil
		}
		target := workflow.RunTarget{Agent: file.Name}
		if file.team != nil {
			target.Members = []sdk.SpawnRequest{}
		}
		return file.Path, target, nil
	})
	if err != nil {
		return nil, err
	}
	bound := make(map[string]bool)
	var bind func(string) error
	bind = func(id string) error {
		if bound[id] {
			return nil
		}
		target := program.Targets[id]
		file := sources[id]
		if target.Workflow != nil {
			doc.HostInputs = append(slices.Clone(doc.HostInputs), file.sourcePath, file.Path)
			if err := workflow.WalkSteps(target.Workflow.Steps, func(step workflow.Step) error {
				call := step.Invoke
				if call == nil {
					return nil
				}
				if call.Reuse != "" && sources[call.Definition].Kind != "Agent" {
					return fmt.Errorf("%q must resolve to Agent", call.Definition)
				}
				if err := bind(call.Definition); err != nil {
					return err
				}
				if call.Reuse != "" {
					settings, err := code.ResolveAgentConfig(code.DefaultAgentConfig(), doc.Defaults, doc.Agents[program.Targets[call.Definition].Agent])
					if err != nil {
						return err
					}
					if settings.DeleteOnTaskEnd {
						return fmt.Errorf("reuse %q requires an agent retained after task completion", call.Reuse)
					}
				}
				return nil
			}); err != nil {
				return fmt.Errorf("%s: %w", id, err)
			}
		} else {
			agent := file.agent
			if file.team != nil {
				teamDoc := *doc
				teamDoc.Agents = maps.Clone(doc.Agents)
				members, err := bindTeam(ctx, catalog, &teamDoc, file)
				if err != nil {
					return err
				}
				for _, member := range members {
					doc.Agents[member.Name] = teamDoc.Agents[member.Name]
					doc.AgentSources[member.Name] = teamDoc.AgentSources[member.Name]
				}
				if len(members) > 0 {
					target.Members = members
				}
				doc.HostInputs = teamDoc.HostInputs
				doc.SourceTargets = teamDoc.SourceTargets
				teamDoc.Root.Capabilities.Subagents = maps.Clone(teamDoc.Root.Capabilities.Subagents)
				for _, member := range members {
					if err := requireSubagent(doc.Defaults, &teamDoc.Root, member.Name); err != nil {
						return err
					}
				}
				agent = &teamDoc.Root
			}
			target.Agent = file.Name
			if agent == nil {
				return fmt.Errorf("unsupported definition %s", file.Path)
			}
			if catalog.named["agent:"+file.Name] != file {
				target.Agent = fmt.Sprintf("run-%d-%s", len(bound), file.Name)
				if _, exists := doc.Agents[target.Agent]; exists {
					return fmt.Errorf("agent name %q is reserved", target.Agent)
				}
				copy := *agent
				copy.Name = &target.Agent
				doc.Agents[target.Agent] = copy
				doc.AgentSources[target.Agent] = file.sourcePath
				recordAgentSource(doc, file)
			}
			if err := requireSubagent(doc.Defaults, &doc.Root, target.Agent); err != nil {
				return err
			}
			if doc.Root.Subagents == nil {
				var names []string
				if doc.Defaults.Subagents != nil {
					names = slices.Clone(*doc.Defaults.Subagents)
				}
				doc.Root.Subagents = &names
			}
			if !slices.Contains(*doc.Root.Subagents, target.Agent) {
				names := append(slices.Clone(*doc.Root.Subagents), target.Agent)
				doc.Root.Subagents = &names
			}
		}
		program.Targets[id] = target
		bound[id] = true
		return nil
	}
	if err := bind(program.Root); err != nil {
		return nil, err
	}
	return program, nil
}

func requireSubagent(defaults agentrecipe.AgentConfigUpdate, owner *agentrecipe.AgentConfigUpdate, name string) error {
	selected, explicit := owner.Capabilities.Subagents[name]
	if !explicit {
		selected, explicit = defaults.Capabilities.Subagents[name]
	}
	if explicit && !selected {
		return fmt.Errorf("required subagent %q is disabled", name)
	}
	if owner.Capabilities.Subagents == nil {
		owner.Capabilities.Subagents = map[string]bool{}
	}
	owner.Capabilities.Subagents[name] = true
	return nil
}
