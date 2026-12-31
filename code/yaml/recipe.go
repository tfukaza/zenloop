package yaml

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/internal/credentialstatus"
	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	"github.com/tfukaza/zenloop/code/toolcontainer"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/workflow"
	"github.com/tfukaza/zenloop/sdk/workspace"
	yamlv3 "go.yaml.in/yaml/v3"
)

// recipe records the declarative input to binding and the names of externally
// configured MCP servers. Live clients and MCP configuration secrets stay out.
type recipe struct {
	ToolPlacement api.ToolPlacement
	Source        definitionSource
	Document      string
	Overrides     string
	Clients       map[string]clientDefinition
	WorkLimits    code.SessionSettings
	MCP           []mcpBinding
}

type mcpBinding struct {
	Provider  bool
	Connector string
	Name      string
	Command   string
	Cwd       string
	URL       string
	ArgsHash  [32]byte
}

func safeEndpoint(value string) bool {
	if value == "" {
		return true
	}
	u, err := url.Parse(value)
	return err == nil && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

type definitionSource struct {
	Agent    string
	Team     string
	File     string
	Workflow string
	Pinned   bool
}

// IsDefinitionRecipe reports whether the saved session selected a standalone definition.
func IsDefinitionRecipe(raw json.RawMessage) (bool, error) {
	var metadata struct{ Source definitionSource }
	if err := json.Unmarshal(raw, &metadata); err != nil {
		return false, err
	}
	return metadata.Source != (definitionSource{}), nil
}

func selectRoot(ctx context.Context, files *workspace.FS, doc *code.Config, source definitionSource) ([]sdk.SpawnRequest, error) {
	count := 0
	for _, value := range []string{source.Agent, source.Team, source.File} {
		if value != "" {
			count++
		}
	}
	if count == 0 {
		return nil, nil
	}
	if count != 1 {
		return nil, fmt.Errorf("select one of an agent, team, or definition file")
	}
	if source.Agent != "" {
		agent, ok := doc.Agents[source.Agent]
		if !ok {
			return nil, fmt.Errorf("unknown agent definition %q", source.Agent)
		}
		doc.Root = agent
		doc.RootSource = doc.AgentSources[source.Agent]
		return nil, nil
	}
	catalog := newDefinitionCatalog(files)
	var file *definitionFile
	if source.Team != "" {
		if err := catalog.addGroup(ctx, kindTeam); err != nil {
			return nil, err
		}
		file = catalog.named["team:"+source.Team]
		if file == nil {
			return nil, fmt.Errorf("unknown team definition %q", source.Team)
		}
	} else {
		var err error
		file, err = catalog.read(ctx, source.File)
		if err != nil {
			return nil, err
		}
	}
	if file.agent != nil {
		doc.Root = *file.agent
		doc.RootSource = file.sourcePath
		recordAgentSource(doc, file)
		return nil, nil
	}
	if file.team == nil {
		return nil, fmt.Errorf("%s requires a workflow run", file.Kind)
	}
	return bindTeam(ctx, catalog, doc, file)
}

func bindTeam(ctx context.Context, catalog *definitionCatalog, doc *code.Config, file *definitionFile) ([]sdk.SpawnRequest, error) {
	doc.HostInputs = append(slices.Clone(doc.HostInputs), file.sourcePath, file.Path)
	doc.AgentSources = maps.Clone(doc.AgentSources)
	doc.SourceTargets = maps.Clone(doc.SourceTargets)
	if doc.AgentSources == nil {
		doc.AgentSources = make(map[string]string)
	}
	selected := make(map[string]agentrecipe.AgentConfigUpdate)
	sources := make(map[string]string)
	err := workflow.ValidateTeam(file.team, func(ref string, _ bool) error {
		if name, ok := strings.CutPrefix(ref, "agent:"); ok {
			definition, ok := doc.Agents[name]
			if !ok {
				return fmt.Errorf("unknown agent definition %q", name)
			}
			selected[ref] = definition
			sources[ref] = doc.AgentSources[name]
			return nil
		}
		resolved, err := catalog.resolve(ctx, file, ref)
		if err != nil {
			return err
		}
		if resolved.agent == nil {
			return fmt.Errorf("team role must select an Agent definition")
		}
		selected[ref] = *resolved.agent
		sources[ref] = resolved.sourcePath
		recordAgentSource(doc, resolved)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file.Path, err)
	}
	var members []sdk.SpawnRequest
	for _, role := range file.team.Roles {
		agent := selected[role.Agent]
		name := "team-" + file.team.Name + "-" + role.Name
		if role.Name == file.team.Lead {
			agent.Name = &name
			agent.ResumeOnChildReply = new(false)
			guidance := code.DefaultSystemPrompt
			if doc.Defaults.SystemPrompt != nil {
				guidance = *doc.Defaults.SystemPrompt
			}
			if agent.SystemPrompt != nil {
				guidance = *agent.SystemPrompt
			}
			agent.SystemPrompt = new(guidance + "\n\nTeam lead assignment:\n" + role.Instruction)
			doc.Root = agent
			doc.RootSource = sources[role.Agent]
			continue
		}
		if _, exists := doc.Agents[name]; exists {
			return nil, fmt.Errorf("team role %q conflicts with project agent %q", role.Name, name)
		}
		doc.Agents[name] = agent
		doc.AgentSources[name] = sources[role.Agent]
		members = append(members, sdk.SpawnRequest{Name: name, Instruction: role.Instruction})
	}
	var names []string
	if doc.Root.Subagents != nil {
		names = slices.Clone(*doc.Root.Subagents)
	} else if doc.Defaults.Subagents != nil {
		names = slices.Clone(*doc.Defaults.Subagents)
	}
	for _, member := range members {
		names = append(names, member.Name)
	}
	doc.Root.Subagents = &names
	return members, nil
}

// OpenOptions controls durable recipe capture, restoration, and MCP connection.
type OpenOptions struct {
	ToolContainer *ToolContainer
	Scope         *toolcontainer.Scope
	ScopeOwner    string
	PreparedRun   *PreparedRun
	Persist       bool
	Agent         string
	Team          string
	File          string
	Workflow      string
	Program       **workflow.Program
	Recipe        json.RawMessage
	Clients       map[string]code.ClientDefinition
	OpenMCP       func(context.Context, code.MCPConfig, string) (code.MCPCatalog, func() error, error)
}

// OpenSession binds a single configuration snapshot. The caller owns cleanup
// after a successful return and must close the runtime before calling it.
func OpenSession(ctx context.Context, cfg SessionConfig, options OpenOptions) (setup code.SessionSetup, raw json.RawMessage, cleanup func() error, err error) {
	if ctx == nil {
		return setup, nil, nil, fmt.Errorf("context is required")
	}
	cfg.RootedWorkspace = options.ToolContainer != nil
	if (options.Scope != nil) != (options.ScopeOwner != "") || (options.Scope != nil && !cfg.RootedWorkspace) {
		return setup, nil, nil, fmt.Errorf("borrowed offline scope requires its owner and approved placement")
	}
	if cfg.RootedWorkspace {
		cfg.WorkingDir = options.ToolContainer.manager.ProjectDir()
		if len(cfg.Subagents) != 0 || len(cfg.Skills) != 0 || cfg.Docs != nil || cfg.Sandbox != nil {
			return setup, nil, nil, fmt.Errorf("offline extensions must be registered in the tool image")
		}
	}
	files, err := openWorkspace(cfg.WorkingDir, cfg.RootedWorkspace)
	if err != nil {
		return setup, nil, nil, err
	}
	defer files.Close()
	cfg.WorkingDir = files.WorkingDir()
	placement := options.ToolContainer.Placement()
	placement.OwnerSessionID = options.ScopeOwner
	var doc code.Config
	var members []sdk.SpawnRequest
	source := definitionSource{Agent: options.Agent, Team: options.Team, File: options.File, Workflow: options.Workflow}
	if options.PreparedRun != nil {
		prepared := options.PreparedRun
		doc, members, source = prepared.document, prepared.members, prepared.source
		doc.Agents = maps.Clone(doc.Agents)
		if options.Program != nil {
			*options.Program = prepared.program
		}
	} else if len(options.Recipe) == 0 {
		catalog := newDefinitionCatalog(files)
		doc, err = loadWithCatalog(ctx, files, catalog)
		if err == nil {
			var program *workflow.Program
			if options.Program != nil && (source.Workflow != "" || source.File != "") {
				program, err = compileWorkflow(ctx, catalog, &doc, source.Workflow, source.File)
				*options.Program = program
				source.Pinned = program != nil
			}
			if err == nil && program == nil {
				members, err = selectRoot(ctx, files, &doc, source)
			}
		}
	} else {
		if source != (definitionSource{}) {
			return setup, nil, nil, fmt.Errorf("a saved recipe already selects its agent")
		}
		var current code.MCPConfig
		var saved recipe
		err = json.Unmarshal(options.Recipe, &saved)
		if err == nil && saved.ToolPlacement.OwnerSessionID != "" {
			err = fmt.Errorf("shared offline child history is inspectable only")
		}
		if err == nil && (saved.ToolPlacement.ImageID != placement.ImageID || (saved.ToolPlacement.Mode == "offline") != cfg.RootedWorkspace) {
			err = fmt.Errorf("saved session requires its original tool placement and image")
		}
		if err == nil && len(saved.MCP) != 0 {
			var root rootConfig
			root, err = readRootConfig(ctx, files)
			current = root.MCP
		}
		if err == nil {
			source = saved.Source
			doc, cfg, err = decodeRecipe(files, cfg, saved, current)
		}
	}
	if err != nil {
		return setup, nil, nil, err
	}
	if options.Clients != nil {
		doc.Clients = options.Clients
	}
	if err := doc.MCP.Validate(cfg.RootedWorkspace); err != nil {
		return setup, nil, nil, err
	}
	if !cfg.RootedWorkspace {
		for name, server := range doc.MCP.Servers {
			if server.Connector != "" {
				return setup, nil, nil, fmt.Errorf("MCP server %q requires a managed tool container", name)
			}
		}
	}
	if cfg.RootedWorkspace {
		if err := options.ToolContainer.approveClients(doc.Clients); err != nil {
			return setup, nil, nil, err
		}
	}
	switch {
	case source.Team != "" || source.Workflow != "" || source.File != "" || source.Pinned:
		cfg.ModelRunRootRole = code.ModelRunRole{Disabled: true}
	case source.Agent != "":
		cfg.ModelRunRootRole = code.ModelRunRole{Agent: source.Agent}
	}
	raw = options.Recipe
	if options.Persist && len(raw) == 0 {
		raw, err = saveDocumentRecipe(doc, cfg, source, placement)
		if err != nil {
			return setup, nil, nil, err
		}
	}
	cleanup = func() error { return nil }
	scope := options.Scope
	if cfg.RootedWorkspace {
		if scope == nil {
			scope, err = options.ToolContainer.manager.Start(ctx, doc.MCP)
			if err != nil {
				return setup, nil, nil, err
			}
			cleanup = scope.Close
		} else if err := scope.CheckMCP(options.ToolContainer.manager, doc.MCP); err != nil {
			return setup, nil, nil, err
		}
		bindings, err := scope.Bind(code.Bindings(cfg))
		if err != nil {
			return setup, nil, nil, errors.Join(err, cleanup())
		}
		cfg = SessionConfig(bindings)
	} else if local := doc.MCP.ZenLoopServers(); options.OpenMCP != nil && len(local.Servers) != 0 {
		var closeMCP func() error
		cfg.MCP, closeMCP, err = options.OpenMCP(ctx, cloneMCP(local), cfg.WorkingDir)
		if closeMCP != nil {
			cleanup = closeMCP
		}
		if err != nil {
			return setup, nil, nil, errors.Join(err, cleanup())
		}
	}
	closeResources := cleanup
	defer func() {
		if err != nil {
			err = errors.Join(err, closeResources())
		}
	}()
	setup, err = bindSnapshot(ctx, cfg, doc, raw, source)
	if err != nil {
		return code.SessionSetup{}, nil, nil, err
	}
	if scope != nil {
		setup.Config.ToolLifetime = scope.Done()
	}
	if len(options.Recipe) != 0 {
		setup.Config.RestoreAgent = func(ctx context.Context, agent sdk.AgentCheckpoint) (*sdk.Agent, error) {
			if err := agent.ValidateDefinitionPath(); err != nil {
				return nil, err
			}
			files, err := openWorkspace(cfg.WorkingDir, cfg.RootedWorkspace)
			if err != nil {
				return nil, err
			}
			defer files.Close()
			var saved recipe
			if err := json.Unmarshal(agent.Binding, &saved); err != nil {
				return nil, err
			}
			childDoc, childCfg, err := decodeRecipe(files, cfg, saved, doc.MCP)
			if err != nil {
				return nil, err
			}
			child, err := bindSnapshot(ctx, childCfg, childDoc, agent.Binding, saved.Source)
			if err != nil {
				return nil, err
			}
			if len(agent.DefinitionPath) == 0 {
				return child.Root, nil
			}
			// File agents share the same named catalog at every level.
			name := agent.DefinitionPath[len(agent.DefinitionPath)-1]
			return namedDefinition(child.Root, name, cfg.Subagents)
		}
	}
	setup.InitialChildren = members
	return setup, raw, cleanup, nil
}

func bindSnapshot(ctx context.Context, cfg SessionConfig, doc code.Config, raw json.RawMessage, source definitionSource) (code.SessionSetup, error) {
	setup, err := bindDocument(ctx, cfg, doc, nil)
	if err != nil {
		return setup, err
	}
	var capture captureRecipe
	if len(raw) != 0 {
		var saved recipe
		if err := json.Unmarshal(raw, &saved); err != nil {
			return setup, err
		}
		capture = recipeCapture(cfg, doc.Clients, source, saved.ToolPlacement)
	}
	bindReloadCallbacks(setup.Root, cfg, doc.Session, doc.MCP, raw, capture, source)
	return setup, nil
}

func saveDocumentRecipe(doc code.Config, cfg SessionConfig, source definitionSource, placement api.ToolPlacement) (json.RawMessage, error) {
	clients := doc.Clients
	out := recipe{ToolPlacement: placement, Source: source, WorkLimits: code.SessionSettings{WorkLimits: cfg.WorkLimits, QueueLimits: cfg.QueueLimits}}
	if clients != nil {
		out.Clients = make(map[string]clientDefinition, len(clients))
	}
	ref := func(c credential.Config) credentialDefinition {
		d := credentialDefinition{Source: string(c.Source)}
		if c.Variable != "" {
			d.Variable = &c.Variable
		}
		return d
	}
	for name, d := range clients {
		if !safeEndpoint(d.BaseURL) || d.Connection.Authenticate != nil || d.Connection.Credential.Source == credential.Callback {
			return nil, fmt.Errorf("client %q cannot be saved", name)
		}
		v := clientDefinition{Provider: d.Provider, BaseURL: d.BaseURL}
		v.Connection.Credential = ref(d.Connection.Credential)
		if g := d.Connection.Gateway; g != nil {
			if !safeEndpoint(g.URL) || g.Authenticate != nil || g.Credential.Source == credential.Callback {
				return nil, fmt.Errorf("client %q gateway cannot be saved", name)
			}
			v.Connection.Gateway = new(struct {
				URL        string               `yaml:"url"`
				Credential credentialDefinition `yaml:"credential"`
			})
			v.Connection.Gateway.URL, v.Connection.Gateway.Credential = g.URL, ref(g.Credential)
		}
		out.Clients[name] = v
	}
	for name, server := range doc.MCP.Servers {
		if !safeEndpoint(server.URL) {
			return nil, fmt.Errorf("MCP server %q URL cannot be saved", name)
		}
		entry := mcpBinding{Provider: server.Connection == code.MCPConnectionProvider, Name: name, Connector: server.Connector, Command: server.Command, Cwd: server.Cwd, URL: server.URL}
		if cfg.RootedWorkspace {
			entry.ArgsHash = mcpArgsHash(server.Args)
		}
		out.MCP = append(out.MCP, entry)
	}
	slices.SortFunc(out.MCP, func(a, b mcpBinding) int { return strings.Compare(a.Name, b.Name) })
	doc.Clients, doc.MCP = nil, code.MCPConfig{}
	document, err := yamlv3.Marshal(doc)
	if err != nil {
		return nil, err
	}
	overrides, err := yamlv3.Marshal(cfg.RootOverrides)
	if err != nil {
		return nil, err
	}
	out.Document, out.Overrides = string(document), string(overrides)
	return json.Marshal(out)
}

// cloneMCP gives the connector ownership of its configuration.
func cloneMCP(config code.MCPConfig) code.MCPConfig {
	servers := make(map[string]code.MCPServerConfig, len(config.Servers))
	for name, server := range config.Servers {
		server.Args = slices.Clone(server.Args)
		server.Env = maps.Clone(server.Env)
		server.Headers = maps.Clone(server.Headers)
		if server.Credential != nil {
			value := *server.Credential
			server.Credential = &value
		}
		servers[name] = server
	}
	return code.MCPConfig{Servers: servers}
}

func mcpArgsHash(args []string) [32]byte {
	encoded, _ := json.Marshal(args)
	return sha256.Sum256(encoded)
}

func resolveRecipeMCP(current code.MCPConfig, bindings []mcpBinding) (code.MCPConfig, error) {
	if len(bindings) == 0 {
		return code.MCPConfig{}, nil
	}
	selected := code.MCPConfig{Servers: make(map[string]code.MCPServerConfig, len(bindings))}
	for _, binding := range bindings {
		entry, ok := current.Servers[binding.Name]
		if !ok {
			return code.MCPConfig{}, fmt.Errorf("saved MCP server %q is missing", binding.Name)
		}
		if (entry.Connection == code.MCPConnectionProvider) != binding.Provider {
			return code.MCPConfig{}, fmt.Errorf("saved MCP server %q changed its connection ownership", binding.Name)
		}
		if entry.Connector != binding.Connector {
			return code.MCPConfig{}, fmt.Errorf("saved MCP server %q changed its connector profile", binding.Name)
		}
		if entry.Command != binding.Command || entry.Cwd != binding.Cwd || entry.URL != binding.URL || (binding.ArgsHash != [32]byte{} && binding.ArgsHash != mcpArgsHash(entry.Args)) {
			return code.MCPConfig{}, fmt.Errorf("saved MCP server %q changed its command, directory, or URL", binding.Name)
		}
		selected.Servers[binding.Name] = entry
	}
	return selected, nil
}

func recipeCapture(cfg SessionConfig, clients map[string]code.ClientDefinition, source definitionSource, placement api.ToolPlacement) captureRecipe {
	return func(doc code.Config) (json.RawMessage, error) {
		if doc.Clients == nil || cfg.Clients != nil {
			doc.Clients = clients
		}
		return saveDocumentRecipe(doc, cfg, source, placement)
	}
}

func recipeDeclarations(saved recipe) (code.Config, agentrecipe.AgentConfigUpdate, error) {
	var doc code.Config
	var overrides agentrecipe.AgentConfigUpdate
	if err := yamlv3.Unmarshal([]byte(saved.Document), &doc); err != nil {
		return doc, overrides, err
	}
	if err := yamlv3.Unmarshal([]byte(saved.Overrides), &overrides); err != nil {
		return doc, overrides, err
	}
	doc.Clients = fileClients(saved.Clients)
	return doc, overrides, nil
}

func decodeRecipe(files *workspace.FS, cfg SessionConfig, saved recipe, mcp code.MCPConfig) (code.Config, SessionConfig, error) {
	doc, overrides, err := recipeDeclarations(saved)
	if err != nil {
		return doc, cfg, err
	}
	cfg.RootOverrides = overrides
	for _, skill := range doc.Skills {
		if skill.Path != "" {
			if _, err := files.Stat(skill.Path); err != nil {
				return doc, cfg, fmt.Errorf("saved skill %q: %w", skill.Name, err)
			}
		}
	}
	doc.MCP, err = resolveRecipeMCP(mcp, saved.MCP)
	cfg.WorkLimits, cfg.QueueLimits = saved.WorkLimits.WorkLimits, saved.WorkLimits.QueueLimits
	return doc, cfg, err
}

func recordAgentSource(doc *code.Config, file *definitionFile) {
	if doc.SourceTargets == nil {
		doc.SourceTargets = make(map[string]string)
	}
	doc.SourceTargets[file.sourcePath] = file.Path
}

type captureRecipe func(code.Config) (json.RawMessage, error)

func bindReloadCallbacks(root *sdk.Agent, cfg SessionConfig, session code.SessionSettings, mcp code.MCPConfig, binding json.RawMessage, capture captureRecipe, source definitionSource) {
	seen := map[*sdk.Agent]bool{}
	var visit func(*sdk.Agent, bool)
	visit = func(a *sdk.Agent, isRoot bool) {
		if a == nil || seen[a] || slices.Contains(cfg.Subagents, a) {
			return
		}
		seen[a] = true
		a.CheckpointBinding = binding
		if source.Pinned {
			a.Callbacks.ReloadConfig = nil
		} else if isRoot || a.CatalogKey != "" {
			name := a.Name
			a.Callbacks.ReloadConfig = func(ctx context.Context, current *sdk.Agent) (sdk.AgentUpdate, error) {
				return reloadAgent(ctx, cfg, current, name, isRoot, session, mcp, capture, source)
			}
		}
		for _, child := range a.Subagents {
			visit(child, false)
		}
	}
	visit(root, true)
}

func reloadAgent(ctx context.Context, cfg SessionConfig, current *sdk.Agent, name string, isRoot bool, session code.SessionSettings, mcp code.MCPConfig, capture captureRecipe, source definitionSource) (sdk.AgentUpdate, error) {
	files, err := openWorkspace(cfg.WorkingDir, cfg.RootedWorkspace)
	if err != nil {
		return sdk.AgentUpdate{}, err
	}
	defer files.Close()
	document, err := load(ctx, files)
	if err != nil {
		return sdk.AgentUpdate{}, err
	}
	if _, err := selectRoot(ctx, files, &document, source); err != nil {
		return sdk.AgentUpdate{}, err
	}
	document.Session, document.MCP = session, mcp
	retained, err := code.RetainClients(current.Clients, cfg.Clients, document.Clients)
	if err != nil {
		return sdk.AgentUpdate{}, err
	}
	var binding json.RawMessage
	if capture != nil {
		binding, err = capture(document)
		if err != nil {
			return sdk.AgentUpdate{}, err
		}
	}
	setup, err := bindDocument(ctx, cfg, document, retained)
	if err != nil {
		return sdk.AgentUpdate{}, err
	}
	bindReloadCallbacks(setup.Root, cfg, session, mcp, binding, capture, source)
	target := setup.Root
	if !isRoot {
		target, err = namedDefinition(setup.Root, name, cfg.Subagents)
		if err != nil {
			return sdk.AgentUpdate{}, err
		}
	}
	if err := validateMCPAndNamespaceReload(current, target); err != nil {
		return sdk.AgentUpdate{}, err
	}
	p := target.Parameters
	return sdk.AgentUpdate{
		SourcePath: &target.SourcePath, SourceTarget: &target.SourceTarget, HostInputs: &target.HostInputs,
		CheckpointBinding: binding, Name: &target.Name, Description: &target.Description,
		Policy: &target.Policy, Capabilities: target.Capabilities, OutputSchema: &target.OutputSchema,
		Parameters: sdk.AgentParametersUpdate{
			Images: &p.Images, Model: &p.Model, SystemPrompt: &p.SystemPrompt, SystemPromptSections: &p.SystemPromptSections,
			RunEnd: &p.RunEnd, ResumeOnChildReply: p.ResumeOnChildReply, MaxModelCalls: &p.MaxModelCalls, MaxConcurrentTools: &p.MaxConcurrentTools,
			ModelTimeout: &p.ModelTimeout, ToolTimeout: &p.ToolTimeout, SubagentLifetime: &p.SubagentLifetime,
		},
		Tools: &target.Tools, DeferredTools: &target.DeferredTools, Skills: &target.Skills, Subagents: &target.Subagents,
		Callbacks: sdk.AgentCallbacksUpdate{ManageContext: &target.Callbacks.ManageContext},
	}, nil
}

func validateMCPAndNamespaceReload(current, target *sdk.Agent) error {
	seen := make(map[[2]*sdk.Agent]bool)
	var visit func(*sdk.Agent, *sdk.Agent) error
	visit = func(old, next *sdk.Agent) error {
		pair := [2]*sdk.Agent{old, next}
		if seen[pair] {
			return nil
		}
		seen[pair] = true
		if !slices.EqualFunc(old.MCPServers, next.MCPServers, func(a, b sdk.MCPServer) bool {
			return a.Name == b.Name && a.URL == b.URL && a.Description == b.Description && a.Direct == b.Direct &&
				(a.AllowedTools == nil) == (b.AllowedTools == nil) && slices.Equal(a.AllowedTools, b.AllowedTools)
		}) {
			return fmt.Errorf("agent %q mcp_servers cannot change during a session", old.Name)
		}
		if !slices.EqualFunc(old.ToolNamespaces, next.ToolNamespaces, func(a, b model.ToolNamespace) bool {
			return a.Name == b.Name && a.Description == b.Description && slices.Equal(a.Tools, b.Tools)
		}) {
			return fmt.Errorf("agent %q tool_namespaces cannot change during a session", old.Name)
		}
		for _, child := range old.Subagents {
			i := slices.IndexFunc(next.Subagents, func(candidate *sdk.Agent) bool { return candidate.Name == child.Name })
			if i >= 0 {
				if err := visit(child, next.Subagents[i]); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return visit(current, target)
}

func namedDefinition(root *sdk.Agent, name string, hostAgents []*sdk.Agent) (*sdk.Agent, error) {
	for _, def := range root.Subagents {
		if def.Name == name && !slices.Contains(hostAgents, def) {
			return def, nil
		}
	}
	return nil, fmt.Errorf("source agent %q no longer exists", name)
}

// InspectProject projects declared settings without loading skills or connecting clients.
func InspectProject(ctx context.Context, workingDir string, inspect func(context.Context, string) (credential.KeychainState, error), placements ...*ToolContainer) (api.ProjectSettings, error) {
	if ctx == nil {
		return api.ProjectSettings{}, fmt.Errorf("context is required")
	}
	var placement *ToolContainer
	if len(placements) > 0 {
		placement = placements[0]
	}
	files, err := openWorkspace(workingDir, placement != nil)
	if err != nil {
		return api.ProjectSettings{}, err
	}
	defer files.Close()
	doc, err := loadDeclarations(ctx, files, newDefinitionCatalog(files))
	if err != nil {
		return api.ProjectSettings{}, err
	}
	resolved, err := projectableAgents(doc, agentrecipe.AgentConfigUpdate{})
	if err != nil {
		return api.ProjectSettings{}, err
	}
	result := api.ProjectSettings{
		ToolPlacement:        placement.Placement(),
		Models:               []api.ModelChoice{},
		IdleHibernateAfter:   doc.Session.IdleHibernateAfter.String(),
		DisableIdleWakeup:    doc.Session.WorkQueue.DisableIdleWakeup,
		MaxPendingOperations: doc.Session.QueueLimits.MaxPending,
		MaxPendingBytes:      doc.Session.QueueLimits.MaxBytes,
		OperationBatchSize:   doc.Session.QueueLimits.BatchSize,
		MaxBackgroundTools:   doc.Session.WorkLimits.MaxBackgroundTools,
		MaxSubagents:         doc.Session.WorkLimits.MaxSubagents,
	}
	if placement != nil {
		doc.Clients = placement.clients
	}
	clients := settingsClients(doc.Clients)
	appendModel := func(definition string, effective code.AgentConfig) {
		if effective.Model.ID != "" {
			result.Models = append(result.Models, modelChoice(definition, effective.Model, clients))
		}
	}
	appendModel("defaults", resolved.Defaults)
	appendModel("root", resolved.Root)
	for _, name := range slices.Sorted(maps.Keys(resolved.Children)) {
		appendModel("agent:"+name, resolved.Children[name])
	}
	result.Credentials, err = credentialstatus.Project(ctx, clients, inspect, false)
	return result, err
}

// InspectAgent projects one committed recipe without opening workspace resources.
func InspectAgent(sessionID string, agent sdk.AgentCheckpoint) (api.AgentSettings, error) {
	if err := agent.ValidateDefinitionPath(); err != nil {
		return api.AgentSettings{}, err
	}
	var saved recipe
	if err := json.Unmarshal(agent.Binding, &saved); err != nil {
		return api.AgentSettings{}, fmt.Errorf("decode committed binding: %w", err)
	}
	doc, overrides, err := recipeDeclarations(saved)
	if err != nil {
		return api.AgentSettings{}, fmt.Errorf("decode committed settings: %w", err)
	}
	resolved, err := projectableAgents(doc, overrides)
	if err != nil {
		return api.AgentSettings{}, err
	}
	effective := resolved.Root
	if len(agent.DefinitionPath) != 0 {
		name := agent.DefinitionPath[len(agent.DefinitionPath)-1]
		var ok bool
		effective, ok = resolved.Children[name]
		if !ok {
			return api.AgentSettings{}, fmt.Errorf("saved agent definition %q is unavailable", name)
		}
	}
	if saved.ToolPlacement.Mode == "" {
		saved.ToolPlacement.Mode = "host"
	}
	selected := modelChoice("", effective.Model, settingsClients(doc.Clients))
	return api.AgentSettings{
		ToolPlacement: saved.ToolPlacement, SessionID: sessionID, AgentID: agent.ID, Model: agent.Model,
		Client: selected.Client, Provider: selected.Provider,
		Images: effective.Images, ResumeOnChildReply: agent.ResumeOnChildReply, MaxOutputTokens: effective.Model.MaxOutputTokens,
		MaxModelCalls: effective.Limits.MaxModelCalls, MaxConcurrentTools: effective.Limits.MaxConcurrentTools,
		ModelTimeout: effective.Limits.ModelTimeout.String(), ToolTimeout: effective.Limits.ToolTimeout.String(),
		Pinned: saved.Source.Pinned,
	}, nil
}

// Settings projection resolves only fields that can appear in the metadata.
func projectableAgents(doc code.Config, overrides agentrecipe.AgentConfigUpdate) (code.AgentSettings, error) {
	project := func(update agentrecipe.AgentConfigUpdate) agentrecipe.AgentConfigUpdate {
		return agentrecipe.AgentConfigUpdate{
			Images: update.Images, Limits: update.Limits,
			Model: agentrecipe.ModelOverrides{ID: update.Model.ID, Client: update.Model.Client, MaxOutputTokens: update.Model.MaxOutputTokens},
		}
	}
	doc.Defaults, doc.Root = project(doc.Defaults), project(doc.Root)
	children := make(map[string]agentrecipe.AgentConfigUpdate, len(doc.Agents))
	for name, update := range doc.Agents {
		children[name] = project(update)
	}
	doc.Agents = children
	return doc.ResolveAgents(project(overrides))
}

func settingsClients(clients map[string]code.ClientDefinition) map[string]code.ClientDefinition {
	if clients == nil {
		return code.DefaultClientDefinitions()
	}
	return clients
}

func modelChoice(definition string, m code.ModelDefinition, clients map[string]code.ClientDefinition) api.ModelChoice {
	client := m.Client
	if client == "" && len(clients) == 1 {
		for name := range clients {
			client = name
		}
	}
	return api.ModelChoice{Definition: definition, Model: m.ID, Client: client, Provider: clients[client].Provider}
}
