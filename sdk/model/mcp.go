package model

import (
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// ToolDiscoveryMode identifies who searches deferred tool catalogs.
type ToolDiscoveryMode string

const (
	// ToolDiscoveryClient searches and loads tools through the agent.
	ToolDiscoveryClient ToolDiscoveryMode = "client"
	// ToolDiscoveryHybrid searches through the agent and loads through the provider.
	ToolDiscoveryHybrid ToolDiscoveryMode = "hybrid"
	// ToolDiscoveryProvider delegates search to the provider.
	ToolDiscoveryProvider ToolDiscoveryMode = "provider"
)

// Validate checks a discovery mode. Empty uses hosted search when supported.
func (m ToolDiscoveryMode) Validate() error {
	switch m {
	case "", ToolDiscoveryClient, ToolDiscoveryHybrid, ToolDiscoveryProvider:
		return nil
	default:
		return fmt.Errorf("unknown tool discovery mode %q", m)
	}
}

// ProviderMCP describes an MCP connection owned by the selected provider.
// A nil AllowedTools grants access to every tool. Token is called per generation.
type ProviderMCP struct {
	Name, URL, Description string
	Deferred               bool
	AllowedTools           []string
	Token                  func(context.Context) (string, error) `json:"-"`
}

// Validate checks endpoint and declaration shape without resolving credentials.
func (s ProviderMCP) Validate() error {
	u, err := url.Parse(s.URL)
	if s.Name == "" || err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("provider MCP %q requires a name and a credential-free HTTPS endpoint", s.Name)
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	addr, addrErr := netip.ParseAddr(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		addrErr == nil && (!addr.Unmap().IsGlobalUnicast() || addr.Unmap().IsPrivate()) {
		return fmt.Errorf("provider MCP %q requires a public HTTPS endpoint", s.Name)
	}
	return nil
}

// CloneProviderMCP snapshots the declarations while sharing token resolvers.
func CloneProviderMCP(in []ProviderMCP) []ProviderMCP {
	out := slices.Clone(in)
	for i := range out {
		out[i].AllowedTools = slices.Clone(out[i].AllowedTools)
	}
	return out
}

// ToolNamespace groups tools by their canonical function names.
type ToolNamespace struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Tools       []string `yaml:"tools"`
}

func CloneToolNamespaces(in []ToolNamespace) []ToolNamespace {
	out := slices.Clone(in)
	for i := range out {
		out[i].Tools = slices.Clone(out[i].Tools)
	}
	return out
}

// Distinct declarations with token resolvers cannot safely share prepared requests.
func equalProviderMCP(a, b []ProviderMCP) bool {
	if len(a) == len(b) && len(a) > 0 && &a[0] == &b[0] {
		return true
	}
	return slices.EqualFunc(a, b, func(a, b ProviderMCP) bool {
		return a.Token == nil && b.Token == nil && a.Name == b.Name &&
			a.URL == b.URL && a.Description == b.Description && a.Deferred == b.Deferred &&
			(a.AllowedTools == nil) == (b.AllowedTools == nil) && slices.Equal(a.AllowedTools, b.AllowedTools)
	})
}
