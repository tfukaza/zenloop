package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

type remoteDefinition struct {
	tool protocol.Tool
	raw  json.RawMessage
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
		if page.ResultType == "input_required" {
			return nil, fmt.Errorf("MCP tool discovery requires unsupported human input")
		}
		for _, definition := range page.Tools {
			var remote protocol.Tool
			d := json.NewDecoder(bytes.NewReader(definition))
			d.UseNumber()
			if err = d.Decode(&remote); err != nil {
				return nil, err
			}
			tools = append(tools, remoteDefinition{tool: remote, raw: definition})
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
