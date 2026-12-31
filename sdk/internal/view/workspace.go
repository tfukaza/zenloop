package view

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tfukaza/zenloop/sdk/workspace"
)

// WorkspacePath identifies a managed path. A host-only reservation is distinct
// from an otherwise identical definition source, so a grant for the source
// cannot accidentally grant access to the host's reservation.
type WorkspacePath struct {
	Path                      string
	Tree, Container, HostOnly bool
}

// WorkspaceRegistry retains the shared runtime's managed paths. Its zero value
// is ready for use.
type WorkspaceRegistry struct {
	mu    sync.Mutex
	paths map[WorkspacePath]struct{}
}

func (r *WorkspaceRegistry) Reserve(paths ...WorkspacePath) {
	if len(paths) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paths == nil {
		r.paths = make(map[WorkspacePath]struct{})
	}
	for _, path := range paths {
		r.paths[path] = struct{}{}
	}
}

func (r *WorkspaceRegistry) ReserveHost(rules []workspace.Rule) {
	paths := make([]WorkspacePath, 0, len(rules))
	for _, rule := range rules {
		paths = append(paths, WorkspacePath{Path: rule.Path, Tree: rule.Tree, Container: rule.Container, HostOnly: !rule.Container})
	}
	r.Reserve(paths...)
}

func (r *WorkspaceRegistry) rules(readable map[WorkspacePath]bool) []workspace.Rule {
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

// Workspace caches an agent's borrowed filesystem view for a workspace,
// set of rules, and resource version.
type Workspace struct {
	mu      sync.Mutex
	owner   *workspace.FS
	view    *workspace.FS
	rules   []workspace.Rule
	version uint64
}

// Files returns the scoped filesystem for the given path grants and resource version.
func (v *Workspace) Files(files *workspace.FS, registry *WorkspaceRegistry, readable map[WorkspacePath]bool, version uint64) *workspace.FS {
	rules := registry.rules(readable)
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.view == nil || v.owner != files || v.version != version || !slices.Equal(v.rules, rules) {
		v.owner = files
		v.version = version
		v.rules = rules
		v.view = files.Scoped(workspace.Scope{Revision: workspaceRevisions.Add(1), Rules: rules})
	}
	return v.view
}

var workspaceRevisions atomic.Uint64
