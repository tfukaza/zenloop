package files

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

// walkHostSearchAfter follows symlinks and skips only ancestor directory cycles.
func walkHostSearchAfter(ctx context.Context, files *workspace.FS, scope string, after *searchPosition, includeCurrent bool, visit func(string, string) error) error {
	var ancestors []os.FileInfo
	var walk func(string, string) error
	walk = func(name, relative string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if relative != "" && after != nil {
			position := filepath.ToSlash(relative)
			if compareSearchPaths(position, after.Path) < 0 && !strings.HasPrefix(after.Path, position+"/") {
				return nil
			}
			if position == after.Path && !includeCurrent {
				return nil
			}
		}
		info, err := files.Stat(name)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			if info.Mode().IsRegular() {
				if after != nil && filepath.ToSlash(relative) == after.Path && !includeCurrent {
					return nil
				}
				return visit(name, relative)
			}
			if relative == "" {
				return fmt.Errorf("%s is not a regular file or directory", name)
			}
			return nil
		}
		for _, ancestor := range ancestors {
			if os.SameFile(info, ancestor) {
				return nil
			}
		}
		ancestors = append(ancestors, info)
		defer func() { ancestors = ancestors[:len(ancestors)-1] }()
		entries, err := files.ReadDir(name)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := walk(searchPath(name, entry.Name()), searchPath(relative, entry.Name())); err != nil {
				return err
			}
		}
		return ctx.Err()
	}
	return walk(scope, "")
}

func walkResourceOrHost(c tool.Context, scope string, after *searchPosition, includeCurrent bool, visit func(string, string) error) error {
	if !resource.IsURI(scope) {
		return walkHostSearchAfter(c, c.Files, scope, after, includeCurrent, visit)
	}
	if c.Resources == nil {
		return fmt.Errorf("resource catalog unavailable")
	}
	info, err := c.Resources.Stat(scope)
	var names []string
	if err == nil && !info.IsDir() {
		names = []string{scope}
	} else {
		names, err = c.Resources.Paths(scope, false)
	}
	if err != nil {
		return err
	}
	sort.Slice(names, func(i, j int) bool { return compareSearchPaths(names[i], names[j]) < 0 })
	prefix := scope
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	for _, name := range names {
		if err := c.Err(); err != nil {
			return err
		}
		relative := strings.TrimPrefix(name, prefix)
		if name == scope {
			relative = filepath.Base(scope)
		}
		if after != nil {
			order := compareSearchPaths(relative, after.Path)
			if order < 0 || order == 0 && !includeCurrent {
				continue
			}
		}
		if err := visit(name, relative); err != nil {
			return err
		}
	}
	return nil
}

// compareSearchPaths compares sorted traversal components rather than whole paths.
func compareSearchPaths(a, b string) int {
	for {
		partA, restA, moreA := strings.Cut(a, "/")
		partB, restB, moreB := strings.Cut(b, "/")
		if order := strings.Compare(partA, partB); order != 0 {
			return order
		}
		if !moreA || !moreB {
			if moreA {
				return 1
			}
			if moreB {
				return -1
			}
			return 0
		}
		a, b = restA, restB
	}
}

// searchPath joins without cleaning symlink/.. components before OS resolution.
func searchPath(base, name string) string {
	if resource.IsURI(name) {
		return name
	}
	if resource.IsURI(base) {
		if name == "." || name == "" {
			return base
		}
		if strings.HasSuffix(base, "://") {
			return base + name
		}
		return strings.TrimRight(base, "/") + "/" + name
	}
	if filepath.IsAbs(name) {
		return name
	}
	if name == "." || name == "" {
		return base
	}
	if base == "." || base == "./" || base == "" {
		return name
	}
	return strings.TrimRight(base, string(filepath.Separator)) + string(filepath.Separator) + name
}
