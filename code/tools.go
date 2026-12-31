package code

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	agentrecipe "github.com/tfukaza/zenloop/code/recipe"
	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/capability"
	"github.com/tfukaza/zenloop/sdk/compaction"
	"github.com/tfukaza/zenloop/sdk/credential"
	mcpcatalog "github.com/tfukaza/zenloop/sdk/mcp/catalog"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/tool/background"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
)

type builtinTool struct {
	build          func(Bindings) (tool.Tool, error)
	foregroundOnly bool
}

var builtinTools = map[string]builtinTool{
	"fork_agent": {foregroundOnly: true, build: func(Bindings) (tool.Tool, error) { return sdk.ForkAgentTool(), nil }},
	"view_image": {build: func(Bindings) (tool.Tool, error) { return filetools.ViewImage{}, nil }},
	"read":       {build: func(Bindings) (tool.Tool, error) { return filetools.ReadFile{}, nil }},
	"write":      {build: func(Bindings) (tool.Tool, error) { return filetools.WriteFile{}, nil }},
	"edit":       {build: func(Bindings) (tool.Tool, error) { return filetools.EditFile{}, nil }},
	"search":     {build: func(Bindings) (tool.Tool, error) { return filetools.Search{}, nil }},
	"glob":       {build: func(Bindings) (tool.Tool, error) { return filetools.Glob{}, nil }},
	"bash": {build: func(cfg Bindings) (tool.Tool, error) {
		if cfg.Sandbox != nil {
			return cfg.Sandbox.ShellTool(), nil
		}
		return shell.Shell{}, nil
	}},
	"execute_code": {build: func(cfg Bindings) (tool.Tool, error) {
		if cfg.Sandbox == nil {
			return nil, fmt.Errorf("execute_code requires host sandbox configuration")
		}
		return cfg.Sandbox.CodeTool(), nil
	}},
	"wait_tool":         {foregroundOnly: true, build: func(Bindings) (tool.Tool, error) { return background.WaitTool{}, nil }},
	"wait_agent":        {foregroundOnly: true, build: func(Bindings) (tool.Tool, error) { return background.WaitAgent{}, nil }},
	"list_background":   {foregroundOnly: true, build: func(Bindings) (tool.Tool, error) { return background.ListBackground{}, nil }},
	"cancel_background": {foregroundOnly: true, build: func(Bindings) (tool.Tool, error) { return background.CancelBackground{}, nil }},
}

var executionModes = map[string]tool.ExecutionMode{
	"foreground-only": tool.ForegroundOnly,
	"background-only": tool.BackgroundOnly,
	"model-choice":    tool.ModelChoice,
}

// ToolNames returns an owned, sorted list of selectable harness tools.
// Listing does not construct tools, read configuration, or start resources.
func ToolNames() []string { return slices.Sorted(maps.Keys(builtinTools)) }

func BuildTool(name string, cfg Bindings) (tool.Tool, error) {
	for _, t := range cfg.Tools {
		if t.Definition().Name == name {
			return t, nil
		}
	}
	entry, ok := builtinTools[name]
	if !ok {
		return nil, fmt.Errorf("unknown built-in tool %q", name)
	}
	return entry.build(cfg)
}

// defaultViewImage marks the harness-owned default selection across parameter updates.
type defaultViewImage struct{ tool.Tool }

// MCPServerConfig describes an external server without importing an MCP adapter.
type MCPServerConfig struct {
	Connection  MCPConnection     `yaml:"connection,omitempty"`
	Connector   string            `yaml:"connector,omitempty"`
	Command     string            `yaml:"command"`
	Args        []string          `yaml:"args"`
	Env         map[string]string `yaml:"env"`
	Cwd         string            `yaml:"cwd"`
	URL         string            `yaml:"url"`
	Headers     map[string]string `yaml:"headers"`
	Description string            `yaml:"description"`
	Credential  *MCPCredential    `yaml:"credential,omitempty"`
}

// MCPConnection identifies who connects to the MCP endpoint.
type MCPConnection string

const (
	MCPConnectionZenLoop  MCPConnection = "zenloop"
	MCPConnectionProvider MCPConnection = "provider"
)

// MCPCredential selects a host-managed source for an MCP HTTP bearer token.
type MCPCredential struct {
	Source   credential.Source `yaml:"source"`
	Variable string            `yaml:"variable,omitempty"`
}

// CredentialBinding validates managed authentication and returns its source and
// endpoint-bound account. It does not load the token.
func (s MCPServerConfig) CredentialBinding(name string) (credential.Config, string, error) {
	if s.Credential == nil {
		return credential.Config{}, "", nil
	}
	if strings.TrimSpace(name) == "" || strings.ContainsRune(name, 0) {
		return credential.Config{}, "", fmt.Errorf("invalid MCP server name")
	}
	if s.Command != "" || s.Connector != "" || s.URL == "" {
		return credential.Config{}, "", fmt.Errorf("MCP server %q managed authentication requires a host HTTP URL", name)
	}
	for header := range s.Headers {
		if strings.EqualFold(header, "Authorization") {
			return credential.Config{}, "", fmt.Errorf("MCP server %q cannot combine managed authentication with an Authorization header", name)
		}
	}
	endpoint, err := url.Parse(s.URL)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		return credential.Config{}, "", fmt.Errorf("MCP server %q managed authentication requires a valid HTTP URL", name)
	}
	host := strings.ToLower(endpoint.Hostname())
	address, _ := netip.ParseAddr(host)
	if endpoint.Scheme == "http" && !address.Unmap().IsLoopback() {
		return credential.Config{}, "", fmt.Errorf("MCP server %q authentication requires HTTPS or a loopback IP", name)
	}
	config := credential.Config{Source: s.Credential.Source, Variable: s.Credential.Variable}
	switch config.Source {
	case credential.Environment:
		if config.Variable == "" {
			return credential.Config{}, "", fmt.Errorf("MCP server %q env credential requires a variable", name)
		}
	case credential.Keychain:
		config.Store = CredentialStore
	default:
		return credential.Config{}, "", fmt.Errorf("MCP server %q credential source must be env or keychain", name)
	}
	if err := config.Validate(); err != nil {
		return credential.Config{}, "", fmt.Errorf("MCP server %q: %w", name, err)
	}
	port := endpoint.Port()
	switch {
	case port != "" && !(endpoint.Scheme == "https" && port == "443" || endpoint.Scheme == "http" && port == "80"):
		endpoint.Host = net.JoinHostPort(host, port)
	case strings.Contains(host, ":"):
		endpoint.Host = "[" + host + "]"
	default:
		endpoint.Host = host
	}
	if endpoint.Path == "" {
		endpoint.Path = "/"
	}
	account := fmt.Sprintf("mcp-%x", sha256.Sum256([]byte(name+"\x00"+endpoint.String())))
	return config, account, nil
}

// MCPConfig contains construction-time server configuration; reload does not reconnect it.
type MCPConfig struct {
	Servers map[string]MCPServerConfig `yaml:"servers"`
}

// ZenLoopServers selects the servers that ZenLoop should connect to locally.
func (c MCPConfig) ZenLoopServers() MCPConfig {
	var local MCPConfig
	for name, server := range c.Servers {
		if server.Connection == MCPConnectionProvider {
			continue
		}
		if local.Servers == nil {
			local.Servers = make(map[string]MCPServerConfig)
		}
		local.Servers[name] = server
	}
	return local
}

// Validate checks connection ownership and placement without dialing or reading secrets.
func (c MCPConfig) Validate(offline bool) error {
	_, err := c.providerServers(offline)
	return err
}

func (c MCPConfig) providerServers(offline bool) (map[string]model.ProviderMCP, error) {
	servers := make(map[string]model.ProviderMCP)
	for _, name := range slices.Sorted(maps.Keys(c.Servers)) {
		server := c.Servers[name]
		switch server.Connection {
		case "", MCPConnectionZenLoop:
			continue
		case MCPConnectionProvider:
			if offline {
				return nil, fmt.Errorf("provider MCP server %q requires host tool placement", name)
			}
		default:
			return nil, fmt.Errorf("MCP server %q has unknown connection %q", name, server.Connection)
		}
		if strings.TrimSpace(name) == "" || server.Command != "" || server.Connector != "" || server.Cwd != "" || len(server.Args) != 0 || len(server.Env) != 0 || len(server.Headers) != 0 {
			return nil, fmt.Errorf("provider MCP server %q requires a URL and supports only a managed bearer credential", name)
		}
		binding := model.ProviderMCP{Name: name, URL: server.URL, Description: server.Description}
		if err := binding.Validate(); err != nil {
			return nil, err
		}
		source, account, err := server.CredentialBinding(name)
		if err != nil {
			return nil, err
		}
		if !source.IsZero() {
			binding.Token = func(ctx context.Context) (string, error) {
				return source.Resolve(ctx, account)
			}
		}
		servers[name] = binding
	}
	return servers, nil
}

func cloneMCPAssignments(assignments []agentrecipe.MCPServer) []agentrecipe.MCPServer {
	out := slices.Clone(assignments)
	for i := range out {
		if out[i].AllowedTools != nil {
			names := slices.Clone(*out[i].AllowedTools)
			out[i].AllowedTools = &names
		}
	}
	return out
}

func bindMCPServers(assignments []agentrecipe.MCPServer, cfg Bindings) ([]sdk.MCPServer, error) {
	var attached []sdk.MCPServer
	seen := make(map[string]bool, len(assignments))
	for _, assignment := range assignments {
		name := assignment.Name
		if seen[name] {
			return nil, fmt.Errorf("duplicate mcp_servers entry %q", name)
		}
		seen[name] = true
		server := sdk.MCPServer{Name: name}
		switch assignment.Exposure {
		case "", "deferred":
		case "direct":
			server.Direct = true
		default:
			return nil, fmt.Errorf("mcp_servers entry %q has unknown exposure %q", name, assignment.Exposure)
		}
		if assignment.AllowedTools != nil {
			server.AllowedTools = append([]string{}, (*assignment.AllowedTools)...)
			slices.Sort(server.AllowedTools)
		}
		if remote, ok := cfg.providerMCP[name]; ok {
			server.URL, server.Description, server.Token = remote.URL, remote.Description, remote.Token
		} else if cfg.MCP != nil {
			catalog, ok := cfg.MCP.Server(name)
			if !ok {
				return nil, fmt.Errorf("mcp_servers entry %q is not a configured MCP server", name)
			}
			server.Description, server.Tools, server.Helpers = catalog.Description, slices.Clone(catalog.Tools), slices.Clone(catalog.Helpers)
			for i := range server.Tools {
				member := &server.Tools[i]
				bound, err := tool.WithNestedExecution(member.Tool, tool.Execution(member.Tool))
				if err != nil {
					return nil, fmt.Errorf("MCP server %q: %w", name, err)
				}
				member.Tool = bound
			}
		} else {
			return nil, fmt.Errorf("mcp_servers entry %q is not a configured MCP server", name)
		}
		attached = append(attached, server)
	}
	slices.SortFunc(attached, func(a, b sdk.MCPServer) int { return strings.Compare(a.Name, b.Name) })
	return attached, nil
}

func bindMCPExecution(slot *tool.Tool, policies map[string]ExecutionDefinition) error {
	name := (*slot).Definition().Name
	policy, ok := policies[name]
	if !ok {
		return nil
	}
	bound, err := tool.WithExecution(*slot, policy.options(name))
	if err == nil {
		*slot = bound
	}
	return err
}

func sandboxMCPTools(servers []sdk.MCPServer) []tool.Tool {
	var tools []tool.Tool
	helpers := make(map[string]bool)
	for _, server := range servers {
		for _, member := range server.Tools {
			if server.AllowedTools == nil || slices.Contains(server.AllowedTools, member.Name) {
				tools = append(tools, member.Tool)
			}
		}
		if server.AllowedTools != nil && len(server.AllowedTools) == 0 {
			continue
		}
		for _, helper := range server.Helpers {
			name := helper.Definition().Name
			if helpers[name] {
				continue
			}
			helpers[name] = true
			tools = append(tools, helper)
		}
	}
	return tools
}

// MCPCatalog is a connected host-owned catalog. Close it after dependent sessions finish.
type MCPCatalog interface {
	Server(name string) (mcpcatalog.Server, bool)
}

func configureMCP(document Config, cfg Bindings) (Bindings, error) {
	var err error
	cfg.providerMCP, err = document.MCP.providerServers(cfg.RootedWorkspace)
	if err != nil {
		return cfg, err
	}
	if cfg.MCP == nil {
		if len(document.MCP.ZenLoopServers().Servers) > 0 {
			return cfg, fmt.Errorf("MCP servers require a connected catalog in Bindings.MCP")
		}
		return cfg, nil
	}
	return cfg, nil
}

func isBuiltinLoader(name string) bool { return name == "load_tools" }

func configuredToolNames(settings AgentConfig) []string {
	names := slices.Clone(settings.Tools)
	for _, entry := range settings.DeferredTools {
		names = append(names, entry.Name)
	}
	return names
}

func deferredToolModes(entries []agentrecipe.DeferredTool) (map[string]sdk.DeferredToolMode, error) {
	modes := make(map[string]sdk.DeferredToolMode, len(entries))
	for _, entry := range entries {
		if strings.TrimSpace(entry.Name) == "" {
			return nil, fmt.Errorf("deferred tool names cannot be blank")
		}
		if _, exists := modes[entry.Name]; exists {
			return nil, fmt.Errorf("duplicate deferred tool %q", entry.Name)
		}
		mode := sdk.DeferredToolMode(entry.Mode)
		switch mode {
		case "":
			mode = sdk.DeferredToolHidden
		case sdk.DeferredToolSuggested, sdk.DeferredToolHidden:
		default:
			return nil, fmt.Errorf("deferred tool %q has unknown mode %q", entry.Name, entry.Mode)
		}
		modes[entry.Name] = mode
	}
	return modes, nil
}

// patchToolSelections retains the registered catalog while changing permission
// selections and immediate/deferred classification in one SDK update.
func patchToolSelections(current *sdk.Agent, selected map[string]bool, patch agentrecipe.AgentConfigUpdate, update *sdk.AgentUpdate, bindings Bindings) error {
	catalog := slices.Clone(current.Tools)
	if patch.Tools != nil {
		if slices.Contains(*patch.Tools, model.ToolSearchName) {
			if !slices.ContainsFunc(catalog, func(t tool.Tool) bool { return t.Definition().Name == model.ToolSearchName }) {
				search, err := BuildTool(model.ToolSearchName, bindings)
				if err != nil {
					return err
				}
				catalog = append(catalog, search)
			}
		} else {
			catalog = slices.DeleteFunc(catalog, func(t tool.Tool) bool { return t.Definition().Name == model.ToolSearchName })
		}
	}
	modes := make(map[string]sdk.DeferredToolMode, len(current.DeferredTools))
	for _, entry := range current.DeferredTools {
		catalog = append(catalog, entry.Tool)
		modes[entry.Tool.Definition().Name] = entry.Mode
	}
	next := maps.Clone(selected)
	if next == nil {
		next = map[string]bool{}
	}
	if patch.Tools != nil && !slices.Contains(*patch.Tools, model.ToolSearchName) {
		delete(next, model.ToolSearchName)
	}
	for _, entry := range catalog {
		name := entry.Definition().Name
		_, deferred := modes[name]
		next[name] = selected[name] && ((!deferred && patch.Tools == nil) || (deferred && patch.DeferredTools == nil))
	}
	choose := func(name string) error {
		if !slices.ContainsFunc(catalog, func(t tool.Tool) bool { return t.Definition().Name == name }) {
			return fmt.Errorf("unknown capability %q", name)
		}
		if next[name] {
			return fmt.Errorf("tool %q cannot have multiple exposure policies", name)
		}
		next[name] = true
		return nil
	}
	if patch.Tools != nil {
		for _, name := range *patch.Tools {
			if err := choose(name); err != nil {
				return err
			}
			delete(modes, name)
		}
	}
	if patch.DeferredTools != nil {
		requested, err := deferredToolModes(*patch.DeferredTools)
		if err != nil {
			return err
		}
		for _, entry := range *patch.DeferredTools {
			if entry.Name == model.ToolSearchName || isBuiltinLoader(entry.Name) {
				return fmt.Errorf("%s cannot be deferred", entry.Name)
			}
			if err := choose(entry.Name); err != nil {
				return err
			}
			modes[entry.Name] = requested[entry.Name]
		}
	}
	var direct []tool.Tool
	var deferred []sdk.DeferredTool
	for _, entry := range catalog {
		if _, ok := tool.Implementation(entry).(defaultViewImage); ok {
			replacement, err := tool.Rebind(entry, filetools.ViewImage{})
			if err != nil {
				return err
			}
			entry = replacement
		}
		if mode, ok := modes[entry.Definition().Name]; ok {
			deferred = append(deferred, sdk.DeferredTool{Tool: entry, Mode: mode})
		} else {
			direct = append(direct, entry)
		}
	}
	maps.Copy(next, patch.Capabilities.Tools)
	update.Tools, update.DeferredTools = &direct, &deferred
	update.Capabilities.Tools = next
	return nil
}

// catalogKey identifies effective file settings, excluding host runtime objects.
func catalogKey(settings AgentConfig) (string, error) {
	data, err := json.Marshal(struct {
		Settings          AgentConfig
		CompactionEnabled bool
		Compaction        compaction.Config
		SummaryModel      ModelDefinition
	}{settings, settings.Compaction.Enabled, settings.Compaction.Config, settings.Compaction.Model})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

// ModelRunGrants assigns named compositions to the root and catalog agents.
type ModelRunGrants struct {
	Root   []string            `yaml:"root,omitempty"`
	Agents map[string][]string `yaml:"agents,omitempty"`
}

// ModelRunRole identifies the definition that receives a grant. The zero value is
// the project's ordinary root. Composed runs disable model dispatch.
type ModelRunRole struct {
	Revision [32]byte
	Agent    string
	Disabled bool
}

// Targets looks up the grant for a trusted definition role.
func (g ModelRunGrants) Targets(role ModelRunRole) []string {
	if role.Disabled {
		return nil
	}
	if role.Agent == "" {
		return g.Root
	}
	return g.Agents[role.Agent]
}

// ModelRunRole resolves a caller role against its declarative identity.
func (document Config) ModelRunRole(role ModelRunRole) (ModelRunRole, error) {
	if role.Disabled {
		return role, nil
	}
	caller := document.Root
	if role.Agent != "" {
		caller = document.Agents[role.Agent]
	}
	type connection struct {
		Provider, BaseURL, Gateway string
		Credential                 credential.Config
	}
	connections := make(map[string]connection, len(document.Clients))
	for name, client := range document.Clients {
		route := connection{Provider: client.Provider, BaseURL: client.BaseURL, Credential: client.Connection.Credential}
		if gateway := client.Connection.Gateway; gateway != nil {
			route.Gateway, route.Credential = gateway.URL, gateway.Credential
		}
		connections[name] = route
	}
	type mcpEndpoint struct {
		Command, Cwd, URL string
		Args              []string
	}
	mcp := make(map[string]mcpEndpoint, len(document.MCP.Servers))
	for name, server := range document.MCP.Servers {
		mcp[name] = mcpEndpoint{server.Command, server.Cwd, server.URL, server.Args}
	}
	raw, err := json.Marshal(struct {
		Defaults, Caller agentrecipe.AgentConfigUpdate
		Policy           capability.Policy
		Clients          map[string]connection
		MCP              map[string]mcpEndpoint
	}{document.Defaults, caller, document.Session.Policy, connections, mcp})
	if err != nil {
		return role, err
	}
	role.Revision = sha256.Sum256(raw)
	return role, nil
}

// ModelRunTools connects Code's model tools to a host-owned run service.
type ModelRunTools struct {
	DefinitionInputs []string
	Targets          func(ModelRunRole) []string
	Execute          func(tool.Context, *sdk.Session, ModelRunRole, string, json.RawMessage) (tool.Result, error)
}

type modelRunTool struct {
	role  ModelRunRole
	name  string
	host  *ModelRunTools
	agent *sdk.Session
}

func (t modelRunTool) BindAgent(agent *sdk.Session) tool.Tool {
	t.agent = agent
	return t
}

func (modelRunTool) RequiresForeground() bool { return true }

func (t modelRunTool) Definition() tool.Definition {
	str := map[string]any{"type": "string"}
	boolean := map[string]any{"type": "boolean"}
	props := map[string]any{"run_id": str, "wait": boolean}
	description := "Inspect your run, wait for it, or list your runs by omitting run_id."
	if t.name == "run_definition" {
		description = "Start an approved team or workflow. Set background to true to return a run ID without waiting for completion."
		props = map[string]any{
			"team": str, "workflow": str, "assignment": str,
			"inputs": map[string]any{"type": "object"}, "background": boolean,
		}
	}
	return tool.Definition{
		Name: t.name, Description: description,
		Callbacks: tool.Callbacks{Describe: func(tool.DescriptionContext) (string, error) {
			if t.host == nil || t.host.Targets == nil {
				return "", tool.ErrToolHidden
			}
			targets := t.host.Targets(t.role)
			if len(targets) == 0 {
				return "", tool.ErrToolHidden
			}
			if t.name == "run_definition" {
				return description + " Allowed targets: " + fmt.Sprint(targets), nil
			}
			return description, nil
		}},
		Parameters:   map[string]any{"type": "object", "properties": props, "additionalProperties": false},
		OutputSchema: map[string]any{"type": "object"},
	}
}

func (t modelRunTool) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	if t.agent == nil || t.host == nil || t.host.Execute == nil || t.host.Targets == nil || len(t.host.Targets(t.role)) == 0 {
		return tool.Result{}, fmt.Errorf("model runs are unavailable for this agent")
	}
	return t.host.Execute(ctx, t.agent, t.role, t.name, raw)
}

func (b *graphBinder) bindModelRunTools(def *sdk.Agent, entry fileAgent) error {
	role := b.config.ModelRunRootRole
	if !entry.root && !role.Disabled {
		role = ModelRunRole{Agent: entry.path}
	}
	if len(b.modelRunDocument.Session.ModelRuns.Targets(role)) == 0 {
		return nil
	}
	role, err := b.modelRunDocument.ModelRunRole(role)
	if err != nil {
		return err
	}
	for _, name := range []string{"run_definition", "run_status"} {
		enabled, specified := entry.settings.Capabilities.Tools[name]
		def.Capabilities.Tools[name] = (!specified || enabled) && capability.Permits(name, entry.settings.Policy.Tools, b.config.sessionPolicy.Tools)
		def.Tools = append(def.Tools, modelRunTool{role: role, name: name, host: b.config.ModelRuns})
	}
	return nil
}

//go:generate go run github.com/tfukaza/zenloop/sdk/cmd/zenloop-toolgen .
