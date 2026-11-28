package sdk

import (
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/tfukaza/zenloop/sdk/workspace"
)

var fileViewVersions atomic.Uint64

type managedPath struct {
	Path                      string
	Tree, Container, HostOnly bool
}

func (s *sessionRuntime) reserveDefinitionPaths(root *preparedDefinition) {
	s.managedMu.Lock()
	defer s.managedMu.Unlock()
	seen := make(map[*preparedDefinition]bool)
	var visit func(*preparedDefinition)
	visit = func(d *preparedDefinition) {
		if seen[d] {
			return
		}
		seen[d] = true
		for _, path := range []string{d.sourcePath, d.sourceTarget} {
			if path != "" {
				s.managedPaths[managedPath{Path: path}] = struct{}{}
			}
		}
		for _, path := range d.hostInputs {
			s.managedPaths[managedPath{Path: path, HostOnly: true}] = struct{}{}
		}
		for _, def := range d.catalogSkills {
			if def.Path != "" {
				s.managedPaths[managedPath{Path: skillSourceDirectory(def.Path), Tree: true}] = struct{}{}
			}
		}
		for _, child := range d.catalogSubagents {
			visit(child)
		}
	}
	visit(root)
}

// Preserve parent and symlink components in a source path.
func skillSourceDirectory(path string) string {
	i := strings.LastIndexByte(path, byte(filepath.Separator))
	if i < 0 {
		return "."
	}
	if i == 0 {
		return path[:1]
	}
	return path[:i]
}

func (a *Session) filesForDefinition(d *preparedDefinition) *workspace.FS {
	files := a.session.files
	if files == nil {
		return nil
	}
	a.session.reserveDefinitionPaths(d)
	read := map[managedPath]bool{{Path: d.sourcePath}: true, {Path: d.sourceTarget}: true}
	for _, child := range d.subagents {
		read[managedPath{Path: child.sourcePath}] = true
		read[managedPath{Path: child.sourceTarget}] = true
	}
	for _, def := range d.skills {
		if def.Path != "" {
			read[managedPath{Path: skillSourceDirectory(def.Path), Tree: true}] = true
		}
	}
	a.session.managedMu.Lock()
	var rules []workspace.Rule
	for path := range a.session.managedPaths {
		rules = append(rules, workspace.Rule{Path: path.Path, Tree: path.Tree, Container: path.Container, Read: read[path]})
	}
	a.session.managedMu.Unlock()
	slices.SortFunc(rules, func(a, b workspace.Rule) int {
		if n := strings.Compare(a.Path, b.Path); n != 0 {
			return n
		}
		flags := func(r workspace.Rule) int {
			n := 0
			if r.Tree {
				n |= 1
			}
			if r.Container {
				n |= 2
			}
			if r.Read {
				n |= 4
			}
			return n
		}
		return flags(a) - flags(b)
	})
	a.fileViewMu.Lock()
	defer a.fileViewMu.Unlock()
	version := d.resources.Version()
	if a.fileView == nil || a.fileResourceVersion != version || !slices.Equal(a.fileView.Scope().Rules, rules) {
		a.fileResourceVersion = version
		a.fileView = files.Scoped(workspace.Scope{Revision: fileViewVersions.Add(1), Rules: rules})
	}
	return a.fileView
}
