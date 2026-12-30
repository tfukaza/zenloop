package sdk

import (
	"github.com/tfukaza/zenloop/sdk/internal/workspaceview"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

func (s *sessionRuntime) reserveDefinitionPaths(root *preparedDefinition) {
	var paths []workspaceview.Path
	seen := make(map[*preparedDefinition]bool)
	var visit func(*preparedDefinition)
	visit = func(d *preparedDefinition) {
		if seen[d] {
			return
		}
		seen[d] = true
		for _, path := range []string{d.sourcePath, d.sourceTarget} {
			if path != "" {
				paths = append(paths, workspaceview.Path{Path: path})
			}
		}
		for _, path := range d.hostInputs {
			paths = append(paths, workspaceview.Path{Path: path, HostOnly: true})
		}
		for _, def := range d.catalogSkills {
			if def.Path != "" {
				paths = append(paths, workspaceview.Path{Path: def.SourceDirectory(), Tree: true})
			}
		}
		for _, child := range d.catalogSubagents {
			visit(child)
		}
	}
	visit(root)
	s.managedPaths.Reserve(paths...)
}

func (a *Session) filesForDefinition(d *preparedDefinition) *workspace.FS {
	files := a.session.files
	if files == nil {
		return nil
	}
	a.session.reserveDefinitionPaths(d)
	read := map[workspaceview.Path]bool{{Path: d.sourcePath}: true, {Path: d.sourceTarget}: true}
	for _, child := range d.subagents {
		read[workspaceview.Path{Path: child.sourcePath}] = true
		read[workspaceview.Path{Path: child.sourceTarget}] = true
	}
	for _, def := range d.skills {
		if def.Path != "" {
			read[workspaceview.Path{Path: def.SourceDirectory(), Tree: true}] = true
		}
	}
	return a.fileView.View(files, &a.session.managedPaths, read, d.resources.Version())
}
