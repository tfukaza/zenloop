package yaml

import (
	"context"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/configfile"
	agentrecipe "github.com/tfukaza/zenloop/sdk/recipe"
	"github.com/tfukaza/zenloop/sdk/workflow"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

type definitionFile struct {
	api.Definition
	sourcePath string
	agent      *agentrecipe.AgentConfigUpdate
	team       *workflow.Team
	flow       *workflow.Workflow
}

var definitionName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)

// ListDefinitions discovers project definitions by their declared kind and name.
// It validates file syntax and checks that every referenced definition exists.
func ListDefinitions(ctx context.Context, workingDir string) ([]api.Definition, error) {
	return listDefinitions(ctx, workingDir, false)
}

// ListDefinitions reads only the project mounted in this offline placement.
func (p *ToolContainer) ListDefinitions(ctx context.Context) ([]api.Definition, error) {
	return listDefinitions(ctx, p.manager.ProjectDir(), true)
}

func listDefinitions(ctx context.Context, workingDir string, rooted bool) ([]api.Definition, error) {
	files, err := openWorkspace(workingDir, rooted)
	if err != nil {
		return nil, err
	}
	defer files.Close()
	catalog, err := scanDefinitions(ctx, files)
	if err != nil {
		return nil, err
	}
	if err := catalog.validate(ctx); err != nil {
		return nil, err
	}
	out := make([]api.Definition, 0, len(catalog.named))
	for _, file := range catalog.named {
		out = append(out, file.Definition)
	}
	slices.SortFunc(out, func(a, b api.Definition) int {
		if cmp := strings.Compare(a.Kind, b.Kind); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

type definitionCatalog struct {
	files *workspace.FS
	named map[string]*definitionFile
	paths map[string]*definitionFile
}

func newDefinitionCatalog(files *workspace.FS) *definitionCatalog {
	return &definitionCatalog{files: files, named: make(map[string]*definitionFile), paths: make(map[string]*definitionFile)}
}

func scanDefinitions(ctx context.Context, files *workspace.FS) (*definitionCatalog, error) {
	catalog := newDefinitionCatalog(files)
	for _, group := range []struct{ dir, kind string }{
		{subagentDirectory, "Agent"}, {".zenloop/team", "Team"}, {".zenloop/workflows", "Workflow"},
	} {
		if err := catalog.addGroup(ctx, group.dir, group.kind); err != nil {
			return nil, err
		}
	}
	return catalog, nil
}

func (c *definitionCatalog) addGroup(ctx context.Context, dir, kind string) error {
	entries, err := c.files.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		ext := filepath.Ext(entry.Name())
		if entry.IsDir() || (ext != ".yaml" && !(kind == "Agent" && ext == ".md")) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		file, err := c.read(ctx, path)
		if err != nil {
			return err
		}
		if file.Kind != kind {
			return fmt.Errorf("%s: expected kind %s", path, kind)
		}
		key := strings.ToLower(file.Kind) + ":" + file.Name
		if prior := c.named[key]; prior != nil {
			return fmt.Errorf("%s: duplicate %s also defined in %s", path, key, prior.Path)
		}
		c.named[key] = file
	}
	return nil
}

func (c *definitionCatalog) read(ctx context.Context, path string) (*definitionFile, error) {
	requested := path
	if !filepath.IsAbs(path) {
		path = filepath.Join(c.files.WorkingDir(), path)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", requested, err)
	}
	if file := c.paths[canonical]; file != nil {
		return file, nil
	}
	text, err := c.files.ReadText(ctx, canonical, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", requested, err)
	}
	file, err := parseDefinition(text, filepath.Ext(path))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", requested, err)
	}
	file.Path = canonical
	file.sourcePath = requested
	c.paths[canonical] = file
	return file, nil
}

func parseDefinition(text, ext string) (*definitionFile, error) {
	kind := "Agent"
	if ext != ".md" {
		mapping, err := configfile.Mapping(text, true)
		if err != nil {
			return nil, err
		}
		kind = ""
		for i := 0; i < len(mapping.Content); i += 2 {
			if mapping.Content[i].Value == "kind" {
				kind = mapping.Content[i+1].Value
				break
			}
		}
	}
	file := &definitionFile{Definition: api.Definition{Kind: kind}}
	switch kind {
	case "Agent":
		parse := agentrecipe.LoadYAML
		if ext == ".md" {
			parse = agentrecipe.LoadMarkdown
		}
		agent, err := parse(strings.NewReader(text))
		if err != nil {
			return nil, err
		}
		file.Name, file.agent = *agent.Name, &agent
		if agent.Description != nil {
			file.Description = *agent.Description
		}
	case "Team":
		team, err := workflow.LoadTeam(strings.NewReader(text))
		if err != nil {
			return nil, err
		}
		file.Name, file.Description, file.team = team.Name, team.Description, &team
	case "Workflow":
		flow, err := workflow.Load(strings.NewReader(text))
		if err != nil {
			return nil, err
		}
		file.Name, file.Description, file.flow = flow.Name, flow.Description, &flow
	default:
		return nil, fmt.Errorf("unknown definition kind %q", kind)
	}
	if file.agent == nil && !definitionName.MatchString(file.Name) {
		return nil, fmt.Errorf("invalid %s name %q", kind, file.Name)
	}
	return file, nil
}

func (c *definitionCatalog) resolve(ctx context.Context, owner *definitionFile, ref string) (*definitionFile, error) {
	if prefix, _, ok := strings.Cut(ref, ":"); ok && (prefix == "agent" || prefix == "team" || prefix == "workflow") {
		if linked := c.named[ref]; linked != nil {
			return linked, nil
		}
		return nil, fmt.Errorf("unknown definition %q", ref)
	}
	if ref == "" {
		return nil, fmt.Errorf("definition reference is required")
	}
	if !filepath.IsAbs(ref) {
		ref = filepath.Join(filepath.Dir(owner.Path), ref)
	}
	return c.read(ctx, ref)
}

func (c *definitionCatalog) validate(ctx context.Context) error {
	active, done := make(map[*definitionFile]bool), make(map[*definitionFile]bool)
	var visit func(*definitionFile) error
	visit = func(file *definitionFile) error {
		if active[file] {
			return fmt.Errorf("definition cycle at %s", file.Path)
		}
		if done[file] {
			return nil
		}
		active[file] = true
		resolve := func(ref, kind string) error {
			linked, err := c.resolve(ctx, file, ref)
			if err != nil {
				return err
			}
			if kind != "" && linked.Kind != kind {
				return fmt.Errorf("%q must select a %s", ref, kind)
			}
			return visit(linked)
		}
		var err error
		switch {
		case file.team != nil:
			err = workflow.ValidateTeam(file.team, resolve)
		case file.flow != nil:
			err = workflow.ValidateSteps(file.flow.Steps, resolve)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", file.Path, err)
		}
		delete(active, file)
		done[file] = true
		return nil
	}
	keys := make([]string, 0, len(c.named))
	for key := range c.named {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		if err := visit(c.named[key]); err != nil {
			return err
		}
	}
	return nil
}
