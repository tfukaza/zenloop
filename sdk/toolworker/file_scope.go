package toolworker

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

const fileScopeHeader = "zenloop-files-bin"
const maxFileScopeBytes = 1 << 20

// FileScope carries the authenticated caller's workspace policy and resource index.
type FileScope struct {
	Workspace       workspace.Scope
	Members         []resource.Member
	ResourceVersion uint64
	DiskSkills      map[string]string
}

func encodeFileScope(c tool.Context) (string, error) {
	scope := FileScope{Workspace: c.Files.Scope(), Members: c.Resources.Members(), ResourceVersion: c.Resources.Version()}
	if scope.Workspace.Revision == 0 {
		return "", fmt.Errorf("worker filesystem scope required")
	}
	relative := func(name string) ([]string, error) {
		path, err := c.Files.Resolve(name)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(c.Files.WorkingDir(), path)
		if err != nil || !filepath.IsLocal(rel) {
			return nil, fmt.Errorf("worker scope path lies outside the workspace")
		}
		if !slices.Contains(strings.Split(path, string(filepath.Separator)), "..") {
			return []string{rel}, nil
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, fmt.Errorf("worker scope path cannot be translated")
		}
		base, err := filepath.EvalSymlinks(c.Files.WorkingDir())
		if err != nil {
			return nil, err
		}
		actual, err := filepath.Rel(base, resolved)
		if err != nil || !filepath.IsLocal(actual) {
			return nil, fmt.Errorf("worker scope path lies outside the workspace")
		}
		if actual == rel {
			return []string{rel}, nil
		}
		return []string{rel, actual}, nil
	}
	rules := scope.Workspace.Rules
	scope.Workspace.Rules = nil
	for _, rule := range rules {
		paths, err := relative(rule.Path)
		if err != nil {
			return "", err
		}
		for _, path := range paths {
			rule.Path = path
			scope.Workspace.Rules = append(scope.Workspace.Rules, rule)
		}
	}
	if len(c.DiskSkills) > 0 {
		scope.DiskSkills = make(map[string]string, len(c.DiskSkills))
		for key, path := range c.DiskSkills {
			paths, err := relative(path)
			if err != nil {
				return "", err
			}
			scope.DiskSkills[key] = paths[len(paths)-1]
		}
	}
	data, err := json.Marshal(scope)
	if len(data) > maxFileScopeBytes {
		return "", fmt.Errorf("worker filesystem scope exceeds size limit")
	}
	return string(data), err
}

func bindFileScope(c tool.Context, values []string, prepare func(tool.Context, FileScope) (tool.Context, error)) (tool.Context, error) {
	invalid := fmt.Errorf("invalid filesystem scope")
	if len(values) != 1 || len(values[0]) > maxFileScopeBytes || c.Files == nil {
		return c, invalid
	}
	var scope FileScope
	if err := json.Unmarshal([]byte(values[0]), &scope); err != nil || scope.Workspace.Revision == 0 {
		return c, invalid
	}
	for _, rule := range scope.Workspace.Rules {
		if !filepath.IsLocal(rule.Path) || filepath.Clean(rule.Path) != rule.Path || rule.Container && (!rule.Tree || rule.Read) {
			return c, invalid
		}
	}
	for key, path := range scope.DiskSkills {
		if !filepath.IsLocal(path) || filepath.Clean(path) != path || key == "" || filepath.Base(key) != key {
			return c, invalid
		}
	}
	c.Files = c.Files.Scoped(scope.Workspace)
	if prepare != nil {
		return prepare(c, scope)
	}
	return c, nil
}
