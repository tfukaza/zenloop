package skill

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/workspace"
	yamlv3 "go.yaml.in/yaml/v3"
)

// Discover reads bounded metadata from immediate child directories of explicit
// roots, in root order and then by directory name. Instruction bodies remain lazy.
func Discover(ctx context.Context, files *workspace.FS, roots ...string) ([]Definition, error) {
	return discover(ctx, files, false, roots)
}

// DiscoverOptional reads the supplied roots, ignoring missing roots.
func DiscoverOptional(ctx context.Context, files *workspace.FS, roots ...string) ([]Definition, error) {
	return discover(ctx, files, true, roots)
}

func discover(ctx context.Context, files *workspace.FS, optionalRoots bool, roots []string) ([]Definition, error) {
	if files == nil {
		return nil, fmt.Errorf("skill discovery requires a session filesystem")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []Definition
	byName := make(map[string]string)
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entries, err := files.ReadDir(root)
		if optionalRoots && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("skill root %s: %w", root, err)
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			dir := entry.Name()
			if root != "." {
				// Keep ancestor components for the OS to resolve through symlinks.
				dir = root + string(filepath.Separator) + dir
			}
			info, err := files.Stat(dir)
			if err != nil {
				return nil, fmt.Errorf("skill directory %s: %w", dir, err)
			}
			if !info.IsDir() {
				continue
			}
			name := dir + string(filepath.Separator) + "SKILL.md"
			f, err := files.OpenRead(name)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("skill %s: %w", name, err)
			}
			d, err := ParseMetadata(f, name)
			_ = f.Close()
			if err != nil {
				return nil, fmt.Errorf("skill %s: %w", name, err)
			}
			if previous, ok := byName[d.Name]; ok {
				return nil, fmt.Errorf("duplicate skill %q: %s and %s", d.Name, previous, d.Path)
			}
			byName[d.Name] = d.Path
			out = append(out, d)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// Load reads skill metadata from a filesystem rooted at the skill directory.
// The source stays caller-owned and instructions are read on demand.
func Load(source fs.FS) (Definition, error) {
	if source == nil {
		return Definition{}, fmt.Errorf("skill source is required")
	}
	f, err := source.Open("SKILL.md")
	if err != nil {
		return Definition{}, err
	}
	defer f.Close()
	definition, err := parseMetadata(f)
	if err != nil {
		return Definition{}, err
	}
	definition.Source = source
	return definition, nil
}

const maxFrontmatterBytes = 64 << 10

// ParseMetadata reads bounded SKILL.md frontmatter.
func ParseMetadata(r io.Reader, path string) (Definition, error) {
	definition, err := parseMetadata(r)
	if err != nil {
		return Definition{}, err
	}
	if definition.Name != filepath.Base(filepath.Dir(path)) {
		return Definition{}, fmt.Errorf("name %q must match directory name", definition.Name)
	}
	definition.Path = path
	return definition, nil
}

func parseMetadata(r io.Reader) (Definition, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), maxFrontmatterBytes)
	if !scanner.Scan() || scanner.Text() != "---" {
		return Definition{}, fmt.Errorf("SKILL.md must start with YAML frontmatter")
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
			return Definition{}, fmt.Errorf("frontmatter exceeds %d bytes", maxFrontmatterBytes)
		}
	}
	if err := scanner.Err(); err != nil {
		return Definition{}, err
	}
	if !closed {
		return Definition{}, fmt.Errorf("unclosed YAML frontmatter")
	}
	var metadata struct {
		Name          string `yaml:"name"`
		Description   string `yaml:"description"`
		Compatibility string `yaml:"compatibility"`
	}
	if err := yamlv3.Unmarshal([]byte(front.String()), &metadata); err != nil {
		return Definition{}, err
	}
	if len(metadata.Name) > 64 || !skillName.MatchString(metadata.Name) {
		return Definition{}, fmt.Errorf("invalid skill name %q", metadata.Name)
	}
	if strings.TrimSpace(metadata.Description) == "" || utf8.RuneCountInString(metadata.Description) > 1024 {
		return Definition{}, fmt.Errorf("description must contain 1–1024 characters")
	}
	if utf8.RuneCountInString(metadata.Compatibility) > 500 {
		return Definition{}, fmt.Errorf("compatibility exceeds 500 characters")
	}
	return Definition{Name: metadata.Name, Description: metadata.Description}, nil
}
