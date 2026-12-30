// Package worker serves tools from inside a managed ZenLoop Code container.
package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/code/internal/projectpaths"
	"io"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/tfukaza/zenloop/code"
	"github.com/tfukaza/zenloop/code/toolcontainer/internal/protocol"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/mcp"
	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	filetools "github.com/tfukaza/zenloop/sdk/tool/files"
	"github.com/tfukaza/zenloop/sdk/tool/sandbox"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
	"github.com/tfukaza/zenloop/sdk/toolworker"
)

// Extensions are trusted implementations compiled into the tool image.
type Extensions struct {
	Tools  []tool.Tool
	Skills []skill.Definition
}

func prepareFileScope(extensions Extensions) func(tool.Context, toolworker.FileScope) (tool.Context, error) {
	return func(ctx tool.Context, scope toolworker.FileScope) (tool.Context, error) {
		resources := resource.NewWorkspace(ctx.Files)
		for name, dir := range scope.DiskSkills {
			source, err := resource.WorkspaceDisk(ctx.Files, dir)
			if err != nil {
				return ctx, err
			}
			resources.MountMembers(resource.SkillsNamespace+name, source, scope.Members)
		}
		for _, def := range extensions.Skills {
			prefix := resource.SkillsNamespace + def.Name
			for _, member := range scope.Members {
				if member.URI == prefix {
					if err := skill.Mount(ctx, resources, def); err != nil {
						return ctx, err
					}
					break
				}
			}
		}
		docs, err := resource.WorkspaceDisk(ctx.Files, projectpaths.Docs)
		if err != nil {
			return ctx, err
		}
		resources.MountMembers(resource.DocsNamespace, docs, scope.Members)
		resources.RestrictMembers(scope.Members, scope.ResourceVersion)
		resources.Seal()
		ctx.Resources = resources
		return ctx, nil
	}
}

type imageReader struct{ filetools.ViewImage }

func (t imageReader) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error) {
	ctx.Agent = &agentctx.Agent{Parameters: agentctx.AgentParameters{Images: true}}
	return t.ViewImage.Execute(ctx, raw)
}

// Serve executes a private, single-connection tool worker on container stdio.
func Serve(ctx context.Context, input io.Reader, output io.WriteCloser, extensions Extensions) (err error) {
	phase := "container socket policy"
	defer func() {
		if err != nil && phase != "" {
			_ = protocol.WriteBootstrap(output, protocol.Catalog{StartupError: phase})
		}
	}()
	if err := restrictSockets(); err != nil {
		return err
	}
	buffer := bufio.NewReaderSize(input, protocol.BootstrapLimit)
	var start protocol.Bootstrap
	if err := protocol.ReadBootstrap(buffer, &start); err != nil {
		return err
	}
	tls, err := protocol.TLSConfig(start.Worker, start.Host)
	if err != nil {
		return err
	}
	phase = "tool and skill catalog"
	manifest := protocol.Catalog{ScopedFiles: true}
	var tools []tool.Tool
	var bridge []tool.Tool
	for _, name := range protocol.ScriptTools {
		t, err := code.BuildTool(name, code.Bindings{})
		if err != nil {
			return err
		}
		tools = append(tools, t)
		bridge = append(bridge, t)
	}
	executor, err := sandbox.New(sandbox.Config{Backend: localRunner{}, Tools: bridge, MaxPayloadBytes: 8 << 20})
	if err != nil {
		return err
	}
	tools = append(tools, shell.Shell{}, executor.CodeTool(), imageReader{})
	for _, t := range extensions.Tools {
		if t == nil || protocol.Reserved(t.Definition().Name) {
			return fmt.Errorf("reserved extension tool name")
		}
		tools = append(tools, t)
	}
	for i, def := range extensions.Skills {
		if def.Files != nil || def.Path != "" {
			return fmt.Errorf("offline compiled skills require inline instructions")
		}
		entry := protocol.Skill{Name: def.Name, Description: def.Description, Instructions: def.Instructions}
		for j, t := range def.Scripts {
			if t == nil {
				return fmt.Errorf("nil skill script")
			}
			name := fmt.Sprintf("zlc_skill_%d_%d", i, j)
			entry.Scripts = append(entry.Scripts, protocol.Script{Name: t.Definition().Name, Remote: name, Execution: tool.Execution(t)})
			implementation := tool.BusinessTool(t)
			tools = append(tools, protocol.NamedTool{Tool: implementation, Name: name})
		}
		manifest.Skills = append(manifest.Skills, entry)
	}
	servers := map[string]mcp.ServerConfig{}
	for name, s := range start.MCP.Servers {
		if s.Connection == code.MCPConnectionProvider || s.URL != "" || s.Command == "" || s.Credential != nil || (s.Cwd != "" && !filepath.IsLocal(s.Cwd)) {
			return fmt.Errorf("invalid offline MCP server %q", name)
		}
		servers[name] = mcp.ServerConfig{InheritEnvironment: true, Command: s.Command, Args: s.Args, Cwd: filepath.Join(protocol.Workspace, s.Cwd), Env: s.Env, Description: s.Description}
	}
	if len(servers) != 0 {
		phase = "stdio MCP catalog"
		client, err := mcp.Connect(ctx, servers)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, client.Close()) }()
		manifest.MCP = make(map[string]protocol.MCPServer, len(servers))
		added := make(map[string]bool)
		for _, name := range slices.Sorted(maps.Keys(servers)) {
			server, _ := client.Server(name)
			entry := protocol.MCPServer{Description: server.Description}
			for _, member := range server.Tools {
				remote := member.Tool.Definition().Name
				entry.Tools = append(entry.Tools, protocol.MCPTool{Name: member.Name, Remote: remote})
				tools = append(tools, member.Tool)
			}
			for _, helper := range server.Helpers {
				remote := helper.Definition().Name
				entry.Helpers = append(entry.Helpers, remote)
				if !added[remote] {
					added[remote] = true
					tools = append(tools, helper)
				}
			}
			manifest.MCP[name] = entry
		}
	}
	phase = "tool contracts"
	server, err := toolworker.NewServer(toolworker.ServerConfig{
		TLS: tls, AllowedClients: []string{protocol.HostIdentity}, Workspace: protocol.Workspace, Tools: tools,
		Limits:      toolworker.Limits{MaxPayloadBytes: 8 << 20, MaxExecutions: 100000, MaxConcurrentExecutions: 16},
		NestedTools: protocol.ScriptTools, ScopedTools: protocol.ScopedTools, PrepareFileScope: prepareFileScope(extensions),
	})
	if err != nil {
		return err
	}
	for _, t := range tools {
		def := t.Definition()
		switch def.Name {
		case "bash":
			def.Description = "Run Bash inside this offline session's container. Commands start in /workspace."
		case "execute_code":
			def.Description = "Run Python inside this offline session's container. Use zenloop_tools.tools to call coding tools granted to this agent."
		}
		manifest.Tools = append(manifest.Tools, protocol.Tool{Definition: def, Foreground: protocol.RequiresForeground(t)})
	}
	if err := protocol.WriteBootstrap(output, manifest); err != nil {
		return err
	}
	phase = ""
	conn, done := protocol.StreamConn(buffer, output)
	return server.Serve(ctx, protocol.Listener(conn, done))
}

type localRunner struct{}

type runnerProcess struct {
	in   io.WriteCloser
	out  io.ReadCloser
	done chan struct{}
	stop context.CancelFunc
}

func (localRunner) Start(ctx context.Context, dir string) (sandbox.Process, error) {
	lifetime, stop := context.WithCancel(ctx)
	cmd := exec.CommandContext(lifetime, "/usr/local/bin/zlc-tool-runner", "--loopback-bridge")
	cmd.Dir = dir
	killGroup := ownProcessGroup(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		stop()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		stop()
		_ = in.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		stop()
		_ = in.Close()
		_ = out.Close()
		return nil, err
	}
	p := &runnerProcess{in: in, out: out, done: make(chan struct{}), stop: stop}
	go func() {
		defer close(p.done)
		_ = cmd.Wait()
		killGroup()
	}()
	return p, nil
}
func (p *runnerProcess) Stdin() io.WriteCloser { return p.in }
func (p *runnerProcess) Stdout() io.ReadCloser { return p.out }
func (p *runnerProcess) Close(ctx context.Context) error {
	p.stop()
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
