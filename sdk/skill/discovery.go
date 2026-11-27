package skill

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/workspace"
	yamlv3 "go.yaml.in/yaml/v3"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Discover reads bounded skill metadata from immediate children of root.
// Missing roots are valid; instruction bodies remain lazy.
func Discover(ctx context.Context, files *workspace.FS, root string) ([]Definition, error) {
	entries, err := files.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Definition
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.IsDir() {
			continue
		}
		name := filepath.Join(root, entry.Name(), "SKILL.md")
		f, err := files.OpenRead(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		d, err := ParseMetadata(f, name)
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, d)
	}
	return out, nil
}

const maxFrontmatterBytes = 64 << 10

// ParseMetadata reads bounded SKILL.md frontmatter.
func ParseMetadata(r io.Reader, path string) (Definition, error) {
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
	if metadata.Name != filepath.Base(filepath.Dir(path)) {
		return Definition{}, fmt.Errorf("name %q must match directory name", metadata.Name)
	}
	if strings.TrimSpace(metadata.Description) == "" || utf8.RuneCountInString(metadata.Description) > 1024 {
		return Definition{}, fmt.Errorf("description must contain 1–1024 characters")
	}
	if utf8.RuneCountInString(metadata.Compatibility) > 500 {
		return Definition{}, fmt.Errorf("compatibility exceeds 500 characters")
	}
	return Definition{Name: metadata.Name, Description: metadata.Description, Path: path}, nil
}
