package yaml

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/skill"
	"github.com/tfukaza/zenloop/sdk/workspace"
	yamlv3 "go.yaml.in/yaml/v3"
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
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), maxFrontmatterBytes)
	if !scanner.Scan() || scanner.Text() != "---" {
		return skill.Definition{}, fmt.Errorf("SKILL.md must start with YAML frontmatter")
	}
	var front strings.Builder
	closed := false
	for scanner.Scan() {
		if scanner.Text() == "---" {
			closed = true
			break
		}
		front.WriteString(scanner.Text())
		front.WriteByte('\n')
		if front.Len() > maxFrontmatterBytes {
			return skill.Definition{}, fmt.Errorf("frontmatter exceeds %d bytes", maxFrontmatterBytes)
		}
	}
	if err := scanner.Err(); err != nil {
		return skill.Definition{}, err
	}
	if !closed {
		return skill.Definition{}, fmt.Errorf("unclosed YAML frontmatter")
	}
	var metadata struct {
		Name          string `yaml:"name"`
		Description   string `yaml:"description"`
		Compatibility string `yaml:"compatibility"`
	}
	if err := yamlv3.Unmarshal([]byte(front.String()), &metadata); err != nil {
		return skill.Definition{}, err
	}
	if len(metadata.Name) > 64 || !skillName.MatchString(metadata.Name) {
		return skill.Definition{}, fmt.Errorf("invalid skill name %q", metadata.Name)
	}
	if metadata.Name != filepath.Base(filepath.Dir(path)) {
		return skill.Definition{}, fmt.Errorf("name %q must match directory name", metadata.Name)
	}
	if strings.TrimSpace(metadata.Description) == "" || utf8.RuneCountInString(metadata.Description) > 1024 {
		return skill.Definition{}, fmt.Errorf("description must contain 1–1024 characters")
	}
	if utf8.RuneCountInString(metadata.Compatibility) > 500 {
		return skill.Definition{}, fmt.Errorf("compatibility exceeds 500 characters")
	}
	return skill.Definition{Name: metadata.Name, Description: metadata.Description, Path: path}, nil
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
