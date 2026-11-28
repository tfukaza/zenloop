package toolcontainer

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/code/internal/agentdirectory"
	"github.com/tfukaza/zenloop/sdk"
	messagingtools "github.com/tfukaza/zenloop/sdk/messaging/tools"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/toolcontainer/internal/protocol"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
)

type mcpCatalog struct {
	tools []tool.Tool
	desc  map[string]string
}

func (m mcpCatalog) Tools() []tool.Tool              { return slices.Clone(m.tools) }
func (m mcpCatalog) Descriptions() map[string]string { return maps.Clone(m.desc) }

type imageBinding struct{ tool.Tool }

func (t imageBinding) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	if ctx.Agent == nil || !ctx.Agent.Parameters.Images {
		return tool.Result{}, fmt.Errorf("image input is disabled")
	}
	return t.Tool.Execute(ctx, raw)
}

type scopeKey struct{}

// WithScope binds an already approved caller tool scope to model dispatch admission.
func WithScope(ctx context.Context, s *Scope) context.Context {
	return context.WithValue(ctx, scopeKey{}, s)
}

// FromContext returns the model caller's live tool scope.
func FromContext(ctx context.Context) *Scope {
	scope, _ := ctx.Value(scopeKey{}).(*Scope)
	return scope
}

// CheckMCP requires a borrowed session to use its owner's original MCP snapshot.
func (s *Scope) CheckMCP(manager *Manager, config code.MCPConfig) error {
	if s.manager != manager {
		return fmt.Errorf("offline child scope belongs to another placement")
	}
	config, err := offlineMCP(manager.ProjectDir(), config)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(s.mcp, config) {
		return fmt.Errorf("offline child requires the caller's MCP snapshot")
	}
	return nil
}

// Bind supplies remote implementations and keeps only application-owned control tools.
func (s *Scope) Bind(bindings code.Bindings) (code.Bindings, error) {
	remote := make(map[string]tool.Tool)
	for _, t := range s.client.Tools() {
		remote[t.Definition().Name] = t
	}
	for _, name := range protocol.FilesystemTools {
		if remote[name] == nil {
			return bindings, fmt.Errorf("offline image lacks built-in tool %q", name)
		}
	}
	for _, t := range bindings.Tools {
		switch tool.Implementation(t).(type) {
		case agentdirectory.Tool, messagingtools.Publish, messagingtools.Subscribe, messagingtools.Unsubscribe, messagingtools.ListQueues, messagingtools.PeekMessages, messagingtools.DeleteQueue:
		default:
			return bindings, fmt.Errorf("host tool %q cannot execute in offline mode", t.Definition().Name)
		}
		if remote[t.Definition().Name] != nil {
			return bindings, fmt.Errorf("offline image conflicts with host control tool")
		}
	}
	tools := slices.Clone(bindings.Tools)
	local := mcpCatalog{desc: s.manifest.MCP}
	for _, t := range s.client.Tools() {
		name := t.Definition().Name
		switch {
		case slices.Contains(s.manifest.MCPTools, name):
			if protocol.Reserved(name) {
				return bindings, fmt.Errorf("reserved MCP tool name %q", name)
			}
			local.tools = append(local.tools, protocol.NamedTool{Tool: t, Name: name, ToolSource: s.manifest.Sources[name]})
		case name == "view_image":
			tools = append(tools, imageBinding{t})
		case strings.HasPrefix(name, "zlc_skill_"):
		case protocol.Reserved(name) && !slices.Contains(protocol.FilesystemTools, name):
			return bindings, fmt.Errorf("reserved offline tool name %q", name)
		default:
			tools = append(tools, t)
		}
	}
	var skills []skill.Definition
	for _, item := range s.manifest.Skills {
		def := skill.Definition{Name: item.Name, Description: item.Description, Instructions: item.Instructions}
		for _, script := range item.Scripts {
			t := remote[script.Remote]
			if t == nil {
				return bindings, fmt.Errorf("offline image lacks declared skill script")
			}
			var binding tool.Tool = protocol.NamedTool{Tool: t, Name: script.Name}
			if script.Execution != (tool.ExecutionOptions{}) {
				var err error
				binding, err = tool.WithExecution(binding, script.Execution)
				if err != nil {
					return bindings, err
				}
			}
			def.Scripts = append(def.Scripts, binding)
		}
		skills = append(skills, def)
	}
	if _, err := skill.NewCatalog(skills); err != nil {
		return bindings, err
	}
	if len(skills) > 0 {
		tools = append(tools, sdk.RunSkillScriptTool())
	}
	catalog, err := mergeMCPCatalogs(append([]mcpCatalog{local}, s.connectors...))
	if err != nil {
		return bindings, err
	}
	for _, t := range catalog.tools {
		name := t.Definition().Name
		if slices.ContainsFunc(tools, func(t tool.Tool) bool { return t.Definition().Name == name }) {
			return bindings, fmt.Errorf("MCP tool %q conflicts with a registered tool", name)
		}
	}
	bindings.Tools, bindings.Skills, bindings.MCP = tools, skills, catalog
	bindings.Sandbox = nil
	if bindings.ModelRuns != nil {
		dispatch := *bindings.ModelRuns
		execute := dispatch.Execute
		dispatch.Execute = func(ctx tool.Context, agent *sdk.Session, role code.ModelRunRole, name string, raw json.RawMessage) (tool.Result, error) {
			ctx.Context = WithScope(ctx.Context, s)
			return execute(ctx, agent, role, name, raw)
		}
		bindings.ModelRuns = &dispatch
	}
	return bindings, nil
}
