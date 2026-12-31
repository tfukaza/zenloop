package yaml

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/workflow"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

type definitionFile struct {
	api.Definition
	sourcePath string
	agent      *agentrecipe.AgentConfigUpdate
	team       *workflow.Team
	flow       *workflow.Workflow
}

// ListDefinitions discovers project definitions by their declared kind and name.
// It validates file syntax and checks that every referenced definition exists.
func ListDefinitions(ctx context.Context, workingDir string) ([]api.Definition, error) {
	return listDefinitions(ctx, workingDir, false)
}

// ListDefinitions reads only the project mounted in this offline placement.
func (p *ToolContainer) ListDefinitions(ctx context.Context) ([]api.Definition, error) {
	return listDefinitions(ctx, p.manager.ProjectDir(), true)
}

func listDefinitions(ctx context.Context, workingDir string, rooted bool) ([]api.Definition, error) {
	files, err := openWorkspace(workingDir, rooted)
	if err != nil {
		return nil, err
	}
	defer files.Close()
	catalog, err := scanDefinitions(ctx, files)
	if err != nil {
		return nil, err
	}
	if err := catalog.validate(ctx); err != nil {
		return nil, err
	}
	out := make([]api.Definition, 0, len(catalog.named))
	for _, file := range catalog.named {
		out = append(out, file.Definition)
	}
	slices.SortFunc(out, func(a, b api.Definition) int {
		if cmp := strings.Compare(a.Kind, b.Kind); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

type definitionCatalog struct {
	files *workspace.FS
	named map[string]*definitionFile
	paths map[string]*definitionFile
}

func newDefinitionCatalog(files *workspace.FS) *definitionCatalog {
	return &definitionCatalog{files: files, named: make(map[string]*definitionFile), paths: make(map[string]*definitionFile)}
}

func scanDefinitions(ctx context.Context, files *workspace.FS) (*definitionCatalog, error) {
	catalog := newDefinitionCatalog(files)
	for _, kind := range []string{kindAgent, kindTeam, kindWorkflow} {
		if err := catalog.addGroup(ctx, kind); err != nil {
			return nil, err
		}
	}
	return catalog, nil
}

// addGroup reads the named definitions of one kind from its directory. Agents
// may be YAML or Markdown files; teams and workflows are YAML files.
func (c *definitionCatalog) addGroup(ctx context.Context, kind string) error {
	dir := definitionDirectories[kind]
	entries, err := c.files.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		ext := filepath.Ext(entry.Name())
		if entry.IsDir() || (ext != ".yaml" && !(kind == kindAgent && ext == ".md")) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		file, err := c.read(ctx, path)
		if err != nil {
			return err
		}
		if file.Kind != kind {
			return fmt.Errorf("%s: expected kind %s", path, kind)
		}
		key := strings.ToLower(file.Kind) + ":" + file.Name
		if prior := c.named[key]; prior != nil {
			return fmt.Errorf("%s: duplicate %s also defined in %s", path, key, prior.Path)
		}
		c.named[key] = file
	}
	return nil
}

func (c *definitionCatalog) read(ctx context.Context, path string) (*definitionFile, error) {
	requested := path
	if !filepath.IsAbs(path) {
		path = filepath.Join(c.files.WorkingDir(), path)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", requested, err)
	}
	if file := c.paths[canonical]; file != nil {
		return file, nil
	}
	text, err := c.files.ReadText(ctx, canonical, maxDefinitionBytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", requested, err)
	}
	file, err := parseDefinition(text, filepath.Ext(path))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", requested, err)
	}
	file.Path = canonical
	file.sourcePath = requested
	c.paths[canonical] = file
	return file, nil
}

// resolve finds the definition that ref selects from owner. "agent:", "team:",
// or "workflow:" followed by a name selects a named definition. Any other
// reference is a file path, relative to owner's directory unless absolute.
func (c *definitionCatalog) resolve(ctx context.Context, owner *definitionFile, ref string) (*definitionFile, error) {
	if prefix, _, ok := strings.Cut(ref, ":"); ok && (prefix == "agent" || prefix == "team" || prefix == "workflow") {
		if linked := c.named[ref]; linked != nil {
			return linked, nil
		}
		return nil, fmt.Errorf("unknown definition %q", ref)
	}
	if ref == "" {
		return nil, fmt.Errorf("definition reference is required")
	}
	if !filepath.IsAbs(ref) {
		ref = filepath.Join(filepath.Dir(owner.Path), ref)
	}
	return c.read(ctx, ref)
}

func (c *definitionCatalog) validate(ctx context.Context) error {
	active, done := make(map[*definitionFile]bool), make(map[*definitionFile]bool)
	var visit func(*definitionFile) error
	visit = func(file *definitionFile) error {
		if active[file] {
			return fmt.Errorf("definition cycle at %s", file.Path)
		}
		if done[file] {
			return nil
		}
		active[file] = true
		check := func(ref string, agentOnly bool) error {
			linked, err := c.resolve(ctx, file, ref)
			if err != nil {
				return err
			}
			if agentOnly && linked.Kind != kindAgent {
				return fmt.Errorf("%q must select an %s definition", ref, kindAgent)
			}
			return visit(linked)
		}
		var err error
		switch {
		case file.team != nil:
			err = workflow.ValidateTeam(file.team, check)
		case file.flow != nil:
			err = workflow.ValidateSteps(file.flow.Steps, check)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", file.Path, err)
		}
		delete(active, file)
		done[file] = true
		return nil
	}
	keys := make([]string, 0, len(c.named))
	for key := range c.named {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		if err := visit(c.named[key]); err != nil {
			return err
		}
	}
	return nil
}

func compileWorkflow(ctx context.Context, catalog *definitionCatalog, doc *code.Config, name, path string) (*workflow.Program, error) {
	if path != "" {
		selected, err := catalog.read(ctx, path)
		if err != nil || selected.flow == nil {
			return nil, err
		}
	}
	if err := catalog.addGroup(ctx, kindTeam); err != nil {
		return nil, err
	}
	if err := catalog.addGroup(ctx, kindWorkflow); err != nil {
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
				if call.Reuse != "" && sources[call.Definition].Kind != kindAgent {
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
					if settings.RunEnd != agentctx.RunEndIdle {
						return fmt.Errorf("reuse %q requires an agent available after a run", call.Reuse)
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
		if err := catalog.addGroup(ctx, kindTeam); err != nil {
			return nil, nil, err
		}
	}
	if slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, "workflow:") }) {
		if err := catalog.addGroup(ctx, kindWorkflow); err != nil {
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
