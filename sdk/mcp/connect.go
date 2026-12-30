// Package mcp adapts optional Model Context Protocol servers to ZenLoop tools.
// Clients own connections; close them after dependent sessions finish.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tfukaza/zenloop/sdk/internal/toolschema"
	"github.com/tfukaza/zenloop/sdk/mcp/catalog"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// ServerConfig configures one server. Exactly one of Command and URL is required.
// Env is the subprocess environment. Set InheritEnvironment to overlay it on the host environment.
// HTTPClient and its transport remain host-owned.
type ServerConfig struct {
	Command            string
	Args               []string
	Env                map[string]string
	InheritEnvironment bool
	Cwd                string
	URL                string
	Headers            map[string]string
	Description        string
	HTTPClient         *http.Client
	// Authenticate adds authentication headers after configured headers are set.
	// Only header changes take effect. The callback must leave the target, method,
	// and payload intact. It cannot be combined with a configured Authorization
	// header or URL user information.
	// It may run concurrently and requires HTTPS or a loopback IP. Redirects are rejected.
	Authenticate func(context.Context, *http.Request) error
}

// Client owns a fixed catalog and shared concurrent connections.
type Client struct {
	sessions     map[string]*protocol.ClientSession
	captures     map[string]*rawTransport
	tools        []tool.Tool
	descriptions map[string]string
	once         sync.Once
	closeErr     error
}

// Connect snapshots configuration and acquires complete tool catalogs before returning.
// Failure closes partially initialized connections. ctx bounds initialization, not client lifetime.
func Connect(ctx context.Context, servers map[string]ServerConfig) (_ *Client, err error) {
	if ctx == nil {
		return nil, fmt.Errorf("MCP context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c := &Client{sessions: map[string]*protocol.ClientSession{}, captures: map[string]*rawTransport{}, descriptions: map[string]string{}}
	defer func() {
		if err != nil {
			err = errors.Join(err, c.Close())
		}
	}()
	names := slices.Sorted(maps.Keys(servers))
	for _, name := range names {
		cfg := servers[name]
		if strings.TrimSpace(name) == "" || (cfg.Command == "") == (cfg.URL == "") {
			return nil, fmt.Errorf("MCP server %q requires exactly one command or URL", name)
		}
		var transport protocol.Transport
		if cfg.Command != "" {
			if cfg.Authenticate != nil {
				return nil, fmt.Errorf("MCP server %q requires HTTP for authentication", name)
			}
			cmd := exec.Command(cfg.Command, slices.Clone(cfg.Args)...)
			cmd.Dir = cfg.Cwd
			env := map[string]string{}
			if cfg.InheritEnvironment {
				for _, entry := range os.Environ() {
					k, v, _ := strings.Cut(entry, "=")
					env[k] = v
				}
			}
			cmd.Env = make([]string, 0, len(env)+len(cfg.Env))
			maps.Copy(env, cfg.Env)
			for _, k := range slices.Sorted(maps.Keys(env)) {
				cmd.Env = append(cmd.Env, k+"="+env[k])
			}
			transport = &protocol.CommandTransport{Command: cmd, TerminateDuration: time.Second}
		} else {
			hc := http.Client{}
			if cfg.HTTPClient != nil {
				hc = *cfg.HTTPClient
			}
			base := hc.Transport
			if base == nil {
				base = http.DefaultTransport
			}
			origin, e := url.Parse(cfg.URL)
			if e != nil || (origin.Scheme != "http" && origin.Scheme != "https") || origin.Host == "" {
				return nil, fmt.Errorf("invalid MCP URL for %q", name)
			}
			if cfg.Authenticate != nil {
				if origin.User != nil {
					return nil, fmt.Errorf("MCP server %q cannot combine authentication with URL user information", name)
				}
				address, _ := netip.ParseAddr(origin.Hostname())
				if origin.Scheme != "https" && !address.Unmap().IsLoopback() {
					return nil, fmt.Errorf("MCP server %q authentication requires HTTPS or a loopback IP", name)
				}
				for header := range cfg.Headers {
					if strings.EqualFold(header, "Authorization") {
						return nil, fmt.Errorf("MCP server %q cannot combine authentication with an Authorization header", name)
					}
				}
				hc.CheckRedirect = func(*http.Request, []*http.Request) error {
					return errors.New("authenticated MCP requests cannot follow redirects")
				}
			}
			hc.Transport = headerTransport{base: base, headers: maps.Clone(cfg.Headers), origin: origin.Scheme + "://" + origin.Host, authenticate: cfg.Authenticate}
			transport = &protocol.StreamableClientTransport{Endpoint: cfg.URL, HTTPClient: &hc, MaxRetries: -1, DisableStandaloneSSE: true, MaxEventSize: maxResponseBytes}
		}
		upstream := protocol.NewClient(&protocol.Implementation{Name: "zenloop", Version: "1"}, &protocol.ClientOptions{Capabilities: &protocol.ClientCapabilities{}, MultiRoundTrip: &protocol.MultiRoundTripOptions{Disabled: true}})
		captureTransport := &rawTransport{Transport: transport, pending: map[jsonrpc.ID]*rawCapture{}}
		session, e := upstream.Connect(ctx, captureTransport, nil)
		if e != nil {
			return nil, fmt.Errorf("connect MCP server %q: %w", name, e)
		}
		c.sessions[name] = session
		c.captures[name] = captureTransport
		c.descriptions[name] = cfg.Description
		if c.descriptions[name] == "" && session.InitializeResult().ServerInfo != nil {
			c.descriptions[name] = session.InitializeResult().ServerInfo.Description
		}
		if session.InitializeResult().Capabilities.Tools == nil {
			continue
		}
		definitions, e := listTools(ctx, session, captureTransport)
		if e != nil {
			return nil, fmt.Errorf("list MCP tools %q: %w", name, e)
		}
		for _, remote := range definitions {
			var output *jsonschema.Schema
			if remote.OutputSchema != nil {
				output, e = toolschema.Compile(name+"-"+remote.Name+"-output", remote.OutputSchema)
				if e != nil {
					return nil, e
				}
			}
			canonical := canonicalName(name, remote.Name)
			member := remoteTool{
				session: session, server: name, remote: remote.Name, output: output, capture: captureTransport, metadata: remote.raw,
				spec: tool.Definition{Name: canonical, Description: remote.Description, Parameters: remote.InputSchema, OutputSchema: resultSchema(canonical, remote.OutputSchema)},
			}
			bound, err := tool.WithNestedExecution(member, tool.ExecutionOptions{})
			if err != nil {
				return nil, err
			}
			c.tools = append(c.tools, bound)
		}
	}
	if len(names) > 0 {
		for _, name := range helperNames {
			t := helper{client: c, name: name}
			if len(t.RuntimeContextMCPServers()) != 0 {
				c.tools = append(c.tools, t)
			}
		}
	}
	registry, e := tool.NewRegistry(c.tools)
	if e != nil {
		return nil, e
	}
	c.tools = nil
	for _, name := range registry.Names() {
		t, _ := registry.Lookup(name)
		c.tools = append(c.tools, t)
	}
	return c, nil
}

// Tools returns registered immutable adapters in deterministic order.
func (c *Client) Tools() []tool.Tool { return slices.Clone(c.tools) }

// Server returns the catalog of a connected server. The client must outlive its sessions.
func (c *Client) Server(name string) (catalog.Server, bool) {
	description, ok := c.descriptions[name]
	if !ok {
		return catalog.Server{}, false
	}
	server := catalog.Server{Name: name, Description: description}
	for _, entry := range c.tools {
		switch t := tool.Implementation(entry).(type) {
		case remoteTool:
			if t.server == name {
				server.Tools = append(server.Tools, catalog.Tool{Name: t.remote, Tool: entry})
			}
		case helper:
			if c.supportsHelper(name, t.name) {
				server.Helpers = append(server.Helpers, entry)
			}
		}
	}
	return server, true
}

// Close releases all connections exactly once. Calls must finish before Close.
func (c *Client) Close() error {
	c.once.Do(func() {
		for _, name := range slices.Sorted(maps.Keys(c.sessions)) {
			c.closeErr = errors.Join(c.closeErr, c.sessions[name].Close())
		}
	})
	return c.closeErr
}
