// Package catalog defines connected MCP tool catalogs independently of transport
// and agent attachment policy.
package catalog

import "github.com/tfukaza/zenloop/sdk/tool"

// Tool associates a server's original tool name with its local implementation.
type Tool struct {
	Name string
	Tool tool.Tool
}

// Server describes the tools and helpers supplied by a connected MCP server.
// Implementations may borrow the connection that produced the catalog.
type Server struct {
	Name, Description string
	Tools             []Tool
	Helpers           []tool.Tool
}
