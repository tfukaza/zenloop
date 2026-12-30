package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tfukaza/zenloop/sdk/tool"
)

// resultTypeInputRequired marks a response that asks for human input.
const resultTypeInputRequired = "input_required"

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
	if exact.ResultType == resultTypeInputRequired {
		return tool.Result{}, fmt.Errorf("MCP server %q requires unsupported human input", t.server)
	}
	if len(raw) > maxResponseBytes {
		return tool.Result{}, fmt.Errorf("MCP result exceeds %d MiB", maxResponseBytes>>20)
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

func resultSchema(name string, structured map[string]any) map[string]any {
	properties := map[string]any{"content": map[string]any{"type": "array"}, "isError": map[string]any{"type": "boolean"}, "_meta": map[string]any{"type": "object"}}
	schema := map[string]any{"type": "object", "properties": properties}
	if structured != nil {
		nested := maps.Clone(structured)
		if _, ok := nested["$id"]; !ok {
			nested["$id"] = "https://zenloop.invalid/mcp/output/" + name
		}
		structured = nested
		schema["if"] = map[string]any{"properties": map[string]any{"isError": map[string]any{"const": true}}, "required": []string{"isError"}}
		schema["else"] = map[string]any{"properties": map[string]any{"structuredContent": structured}}
	}
	return schema
}

type remoteDefinition struct {
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	InputSchema  map[string]any `json:"inputSchema"`
	OutputSchema map[string]any `json:"outputSchema"`
	raw          json.RawMessage
}

func listTools(ctx context.Context, s *protocol.ClientSession, transport *rawTransport) ([]remoteDefinition, error) {
	var tools []remoteDefinition
	cursor := ""
	seen := map[string]bool{}
	for {
		capture := &rawCapture{}
		_, err := s.ListTools(context.WithValue(ctx, captureKey{}, capture), &protocol.ListToolsParams{Cursor: cursor})
		raw := transport.release(capture)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tools      []json.RawMessage `json:"tools"`
			NextCursor string            `json:"nextCursor"`
			ResultType string            `json:"resultType"`
		}
		if err = json.Unmarshal(raw, &page); err != nil {
			return nil, err
		}
		if page.ResultType == resultTypeInputRequired {
			return nil, fmt.Errorf("MCP tool discovery requires unsupported human input")
		}
		for _, definition := range page.Tools {
			var remote remoteDefinition
			d := json.NewDecoder(bytes.NewReader(definition))
			d.UseNumber()
			if err = d.Decode(&remote); err != nil {
				return nil, err
			}
			remote.raw = definition
			tools = append(tools, remote)
		}
		if page.NextCursor == "" {
			return tools, nil
		}
		if seen[page.NextCursor] {
			return nil, fmt.Errorf("MCP tools/list repeated a cursor")
		}
		seen[page.NextCursor] = true
		cursor = page.NextCursor
	}
}
