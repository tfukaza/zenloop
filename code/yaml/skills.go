package yaml

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"regexp"

	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

const maxFrontmatterBytes = 64 << 10

var skillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// DiscoverSkills reads bounded frontmatter from explicit relative or absolute roots.
// Relative roots resolve from the session working directory.
// Skill bodies remain unread until the loading tool is invoked.
func DiscoverSkills(ctx context.Context, files *workspace.FS, roots []string) ([]skill.Definition, error) {
	if files == nil {
		return nil, fmt.Errorf("skill discovery requires a session filesystem")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var definitions []skill.Definition
	byName := make(map[string]skill.Definition)
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entries, err := files.ReadDir(root)
		if err != nil {
			return nil, fmt.Errorf("skill root %s: %w", root, err)
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			info, err := files.Stat(root + string(filepath.Separator) + entry.Name())
			if err != nil {
				return nil, err
			}
			if !info.IsDir() {
				continue
			}
			path := root + string(filepath.Separator) + entry.Name() + string(filepath.Separator) + "SKILL.md"
			if root == "." {
				path = entry.Name() + string(filepath.Separator) + "SKILL.md"
			}
			f, err := files.OpenRead(path)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("skill %s: %w", path, err)
			}
			s, parseErr := parseSkillMetadata(f, path)
			_ = f.Close()
			if parseErr != nil {
				return nil, fmt.Errorf("skill %s: %w", path, parseErr)
			}
			if previous, ok := byName[s.Name]; ok {
				return nil, fmt.Errorf("duplicate skill %q: %s and %s", s.Name, previous.Path, s.Path)
			}
			byName[s.Name] = s
			definitions = append(definitions, s)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return definitions, nil
}

func parseSkillMetadata(r io.Reader, path string) (skill.Definition, error) {
	return skill.ParseMetadata(r, path)
}

func discoverSkillIndex(ctx context.Context, files *workspace.FS) (map[string]skill.Definition, error) {
	definitions, err := DiscoverSkills(ctx, files, []string{skillDirectory})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	index := make(map[string]skill.Definition, len(definitions))
	for _, s := range definitions {
		index[s.Name] = s
	}
	return index, nil
}
