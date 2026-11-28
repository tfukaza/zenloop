package sdk

import (
	"context"
	"errors"
	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/tool"
	"io/fs"
)

func (a *Session) resourceCatalog(ctx context.Context, d *preparedDefinition) (*resource.FS, error) {
	return a.refreshResources(ctx, d, nil, true, true)
}
func (a *Session) refreshResources(ctx context.Context, d *preparedDefinition, previous *resource.FS, skills, docs bool) (*resource.FS, error) {
	r := resource.NewWorkspace(a.session.files)
	defer r.Seal()
	if !skills {
		r.CopyNamespace(previous, "skills://")
	} else {
		for _, s := range d.skills {
			if err := skill.Mount(tool.Context{Context: ctx, Files: a.session.files}, r, s); err != nil {
				return nil, err
			}
		}
	}
	if !docs {
		r.CopyNamespace(previous, "docs://")
		return r, nil
	}
	if err := r.Mount(ctx, "docs://", d.docs); err != nil {
		return nil, err
	}
	if a.session.files == nil || a.session.docsRoot == "" {
		return r, nil
	}
	source, err := resource.WorkspaceDisk(a.session.files, a.session.docsRoot)
	if err != nil {
		return nil, err
	}
	err = r.Mount(ctx, "docs://", source)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	return r, nil
}

// RunSkillScriptTool returns the optional compiled-script dispatcher.
func RunSkillScriptTool() tool.Tool { return skill.Dispatcher{} }

func (a *Session) initializeResources(ctx context.Context) error {
	base := a.preparedDefinition
	next := *base
	resources, err := a.resourceCatalog(ctx, &next)
	if err != nil {
		return err
	}
	next.resources = resources
	cloneDefinitionEdges(base, &next)
	a.session.reserveDefinitionPaths(&next)
	a.preparedDefinition = &next
	return nil
}
