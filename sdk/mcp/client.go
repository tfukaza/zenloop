// Package mcp adapts optional Model Context Protocol servers to Zenloop tools.
// Clients own connections; close them after dependent sessions finish.
package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tfukaza/zenloop/sdk/internal/toolschema"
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
			hc.Transport = headerTransport{base: base, headers: maps.Clone(cfg.Headers), origin: origin.Scheme + "://" + origin.Host}
			transport = &protocol.StreamableClientTransport{Endpoint: cfg.URL, HTTPClient: &hc, MaxRetries: -1, DisableStandaloneSSE: true, MaxEventSize: 8 << 20}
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
		for _, definition := range definitions {
			remote := &definition.tool
			var input map[string]any
			b, e := json.Marshal(remote.InputSchema)
			if e != nil {
				return nil, e
			}
			inputDecoder := json.NewDecoder(strings.NewReader(string(b)))
			inputDecoder.UseNumber()
			if e = inputDecoder.Decode(&input); e != nil {
				return nil, e
			}
			var output *jsonschema.Schema
			if remote.OutputSchema != nil {
				raw, e := json.Marshal(remote.OutputSchema)
				if e != nil {
					return nil, e
				}
				var schema map[string]any
				outputDecoder := json.NewDecoder(strings.NewReader(string(raw)))
				outputDecoder.UseNumber()
				if e = outputDecoder.Decode(&schema); e != nil {
					return nil, e
				}
				output, e = toolschema.Compile(name+"-"+remote.Name+"-output", schema)
				if e != nil {
					return nil, e
				}
			}
			c.tools = append(c.tools, remoteTool{session: session, server: name, remote: remote.Name, output: output, capture: captureTransport, metadata: definition.raw, spec: tool.Definition{Name: canonicalName(name, remote.Name), Description: remote.Description, Parameters: input, OutputSchema: resultSchema(canonicalName(name, remote.Name), remote.OutputSchema)}})
		}
	}
	if len(names) > 0 {
		for _, name := range helperNames {
			c.tools = append(c.tools, helper{client: c, name: name})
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

// Descriptions returns owned server summaries without schemas or credentials.
func (c *Client) Descriptions() map[string]string { return maps.Clone(c.descriptions) }

// Close releases all connections exactly once. Calls must finish before Close.
func (c *Client) Close() error {
	c.once.Do(func() {
		for _, name := range slices.Sorted(maps.Keys(c.sessions)) {
			c.closeErr = errors.Join(c.closeErr, c.sessions[name].Close())
		}
	})
	return c.closeErr
}

type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
	origin  string
}

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if r.URL.Scheme+"://"+r.URL.Host == t.origin {
		for k, v := range t.headers {
			r.Header.Set(k, v)
		}
	}
	response, err := t.base.RoundTrip(r)
	if err == nil && !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		response.Body = &boundedBody{ReadCloser: response.Body, left: 8 << 20}
	}
	return response, err
}

type boundedBody struct {
	io.ReadCloser
	left int64
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.left == 0 {
		var probe [1]byte
		n, err := b.ReadCloser.Read(probe[:])
		if n > 0 {
			return 0, fmt.Errorf("MCP HTTP response exceeds 8 MiB")
		}
		return 0, err
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	return n, err
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_]`)

func canonicalName(server, name string) string {
	raw := "mcp__" + server + "__" + name
	clean := unsafeName.ReplaceAllString(raw, "_")
	sum := sha256.Sum256([]byte(server + "\x00" + name))
	return clean[:min(len(clean), 47)] + fmt.Sprintf("_%x", sum[:8])
}

type remoteTool struct {
	capture        *rawTransport
	metadata       json.RawMessage
	session        *protocol.ClientSession
	server, remote string
	spec           tool.Definition
	output         *jsonschema.Schema
}

func (t remoteTool) Definition() tool.Definition { return t.spec }

// RemoteDefinition returns an owned copy of the complete remote tool definition.
func (t remoteTool) RemoteDefinition() json.RawMessage { return slices.Clone(t.metadata) }

// Source identifies the server independently of the canonical function name.
func (t remoteTool) Source() string { return t.server }
func (t remoteTool) Execute(c tool.Context, args json.RawMessage) (tool.Result, error) {
	var arguments map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(args)))
	decoder.UseNumber()
	if e := decoder.Decode(&arguments); e != nil {
		return tool.Result{}, e
	}
	capture := &rawCapture{}
	defer t.capture.release(capture)
	_, callErr := t.session.CallTool(context.WithValue(c.Context, captureKey{}, capture), &protocol.CallToolParams{Name: t.remote, Arguments: arguments})
	raw := t.capture.release(capture)
	if len(raw) == 0 {
		if callErr != nil {
			return tool.Result{}, callErr
		}
		return tool.Result{}, fmt.Errorf("MCP response capture unavailable")
	}
	if err := c.Err(); err != nil {
		return tool.Result{}, err
	}
	var exact struct {
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
		ResultType string          `json:"resultType"`
	}
	if e := json.Unmarshal(raw, &exact); e != nil {
		return tool.Result{}, e
	}
	if exact.ResultType == "input_required" {
		return tool.Result{}, fmt.Errorf("MCP server %q requires unsupported human input", t.server)
	}
	if len(raw) > 8<<20 {
		return tool.Result{}, fmt.Errorf("MCP result exceeds 8 MiB")
	}
	if !exact.IsError && t.output != nil {
		structured := exact.Structured
		if len(structured) == 0 {
			return tool.Result{}, fmt.Errorf("MCP structured result is missing")
		}
		var e error
		var v any
		d := json.NewDecoder(strings.NewReader(string(structured)))
		d.UseNumber()
		if e = d.Decode(&v); e != nil {
			return tool.Result{}, e
		}
		if e = t.output.Validate(v); e != nil {
			return tool.Result{}, fmt.Errorf("MCP structured result does not match schema: %w", e)
		}
	}
	if exact.IsError {
		return textualResult(raw), fmt.Errorf("MCP tool %s failed", t.remote)
	}
	return textualResult(raw), nil
}

func resultSchema(name string, structured any) map[string]any {
	properties := map[string]any{"content": map[string]any{"type": "array"}, "isError": map[string]any{"type": "boolean"}, "_meta": map[string]any{"type": "object"}}
	schema := map[string]any{"type": "object", "properties": properties}
	if structured != nil {
		raw, _ := json.Marshal(structured)
		var nested map[string]any
		decoder := json.NewDecoder(strings.NewReader(string(raw)))
		decoder.UseNumber()
		_ = decoder.Decode(&nested)
		if _, ok := nested["$id"]; !ok {
			nested["$id"] = "https://zenloop.invalid/mcp/output/" + name
		}
		structured = nested
		schema["if"] = map[string]any{"properties": map[string]any{"isError": map[string]any{"const": true}}, "required": []string{"isError"}}
		schema["else"] = map[string]any{"properties": map[string]any{"structuredContent": structured}}
	}
	return schema
}
