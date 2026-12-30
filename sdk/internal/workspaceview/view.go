// Package workspaceview turns SDK path reservations into cached agent filesystem views.
package workspaceview

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tfukaza/zenloop/sdk/workspace"
)

// Path identifies a managed path. A host-only reservation is distinct from an
// otherwise identical definition source, so a grant for the source cannot
// accidentally grant access to the host's reservation.
type Path struct {
	Path                      string
	Tree, Container, HostOnly bool
}

// Registry retains the shared runtime's managed paths. Its zero value is ready
// for use.
type Registry struct {
	mu    sync.Mutex
	paths map[Path]struct{}
}

func (r *Registry) Reserve(paths ...Path) {
	if len(paths) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paths == nil {
		r.paths = make(map[Path]struct{})
	}
	for _, path := range paths {
		r.paths[path] = struct{}{}
	}
}

func (r *Registry) ReserveHost(rules []workspace.Rule) {
	paths := make([]Path, 0, len(rules))
	for _, rule := range rules {
		paths = append(paths, Path{Path: rule.Path, Tree: rule.Tree, Container: rule.Container, HostOnly: !rule.Container})
	}
	r.Reserve(paths...)
}

func (r *Registry) rules(readable map[Path]bool) []workspace.Rule {
	r.mu.Lock()
	var rules []workspace.Rule
	for path := range r.paths {
		rules = append(rules, workspace.Rule{
			Path: path.Path, Tree: path.Tree, Container: path.Container,
			Read: !path.HostOnly && readable[path],
		})
	}
	r.mu.Unlock()
	slices.SortFunc(rules, func(a, b workspace.Rule) int {
		if n := strings.Compare(a.Path, b.Path); n != 0 {
			return n
		}
		return ruleFlags(a) - ruleFlags(b)
	})
	return rules
}

func ruleFlags(r workspace.Rule) int {
	flags := 0
	if r.Tree {
		flags |= 1
	}
	if r.Container {
		flags |= 2
	}
	if r.Read {
		flags |= 4
	}
	return flags
}

// Cache keeps an agent's borrowed view stable for a workspace, set of rules,
// and resource version.
type Cache struct {
	mu      sync.Mutex
	owner   *workspace.FS
	view    *workspace.FS
	rules   []workspace.Rule
	version uint64
}

func (c *Cache) View(files *workspace.FS, registry *Registry, readable map[Path]bool, version uint64) *workspace.FS {
	rules := registry.rules(readable)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.view == nil || c.owner != files || c.version != version || !slices.Equal(c.rules, rules) {
		c.owner = files
		c.version = version
		c.rules = rules
		c.view = files.Scoped(workspace.Scope{Revision: revisions.Add(1), Rules: rules})
	}
	return c.view
}

var revisions atomic.Uint64
