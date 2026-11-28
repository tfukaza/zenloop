package code

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/credential"
	"github.com/tfukaza/zenloop/sdk/tool"
)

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
		Policy           sdk.CapabilityPolicy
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
		DescriptionCallback: func(tool.DescriptionContext) (string, error) {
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
		},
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
		def.Capabilities.Tools[name] = (!specified || enabled) && capabilityAllowed(name, entry.settings.Policy.Tools, b.config.sessionPolicy.Tools)
		def.Tools = append(def.Tools, modelRunTool{role: role, name: name, host: b.config.ModelRuns})
	}
	return nil
}
