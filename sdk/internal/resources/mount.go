// Package resources mounts the resources assigned to an agent.
package resources

import (
	"context"
	"errors"
	"io/fs"

	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// Mount builds a sealed catalog and reuses the namespaces the caller keeps.
func Mount(ctx context.Context, files *workspace.FS, docsRoot string, assigned []skill.Definition, documentation fs.FS, previous *resource.FS, refreshSkills, refreshDocs bool) (*resource.FS, error) {
	r := resource.NewWorkspace(files)
	defer r.Seal()
	if !refreshSkills {
		r.CopyNamespace(previous, resource.SkillsNamespace)
	} else {
		for _, s := range assigned {
			if err := skill.Mount(tool.Context{Context: ctx, Files: files}, r, s); err != nil {
				return nil, err
			}
		}
	}
	if !refreshDocs {
		r.CopyNamespace(previous, resource.DocsNamespace)
		return r, nil
	}
	if err := r.Mount(ctx, resource.DocsNamespace, documentation); err != nil {
		return nil, err
	}
	if files == nil || docsRoot == "" {
		return r, nil
	}
	source, err := resource.WorkspaceDisk(files, docsRoot)
	if err != nil {
		return nil, err
	}
	err = r.Mount(ctx, resource.DocsNamespace, source)
	if errors.Is(err, resource.ErrMountRootMissing) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	return r, nil
}
