package skill

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
	yamlv3 "go.yaml.in/yaml/v3"
)

// SourceDirectory returns the disk source directory, preserving symlink and
// parent components. It returns an empty string for a non-disk skill.
func (s Definition) SourceDirectory() string {
	name := s.Path
	if name == "" {
		return ""
	}
	i := len(name) - 1
	for i >= 0 && !os.IsPathSeparator(name[i]) {
		i--
	}
	if i < 0 {
		return "."
	}
	if i == len(filepath.VolumeName(name)) {
		return name[:i+1]
	}
	return name[:i]
}

// Mount registers one skill's directory in a resource catalog.
func Mount(ctx tool.Context, resolver *resource.FS, s Definition) error {
	prefix := resource.SkillsNamespace + s.Name
	if s.Source != nil {
		return resolver.Mount(ctx, prefix, s.Source)
	}
	if s.Path != "" {
		if ctx.Files == nil {
			return fmt.Errorf("skill loading requires a session filesystem")
		}
		source, err := resource.WorkspaceDisk(ctx.Files, s.SourceDirectory())
		if err != nil {
			return err
		}
		err = resolver.Mount(ctx, prefix, source)
		if errors.Is(err, resource.ErrMountRootMissing) {
			return resolver.ReserveFile(prefix+"/"+skillFile, source, skillFile)
		}
		return err
	}
	body := "---\nname: " + s.Name + "\ndescription: " + strconv.Quote(s.Description) + "\n---\n" + s.Instructions
	return resolver.Mount(ctx, prefix, instructionFS(body), s.Files)
}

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
			name := dir + string(filepath.Separator) + skillFile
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
	f, err := source.Open(skillFile)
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
		return Definition{}, fmt.Errorf(skillFile + " must start with YAML frontmatter")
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

type instructionFS string

func (s instructionFS) Open(name string) (fs.File, error) {
	if name == "." {
		return instructionDir{s}, nil
	}
	if name != skillFile {
		return nil, fs.ErrNotExist
	}
	return &instructionFile{Reader: *strings.NewReader(string(s)), size: len(s)}, nil
}

type instructionFile struct {
	strings.Reader
	size int
}

func (f *instructionFile) Close() error               { return nil }
func (f *instructionFile) Stat() (fs.FileInfo, error) { return instructionInfo{size: f.size}, nil }

type instructionInfo struct {
	size int
	dir  bool
}

func (i instructionInfo) Name() string {
	if i.dir {
		return "."
	}
	return skillFile
}
func (i instructionInfo) Size() int64 { return int64(i.size) }
func (i instructionInfo) Mode() fs.FileMode {
	if i.dir {
		return fs.ModeDir | 0555
	}
	return 0444
}
func (i instructionInfo) ModTime() time.Time { return time.Time{} }
func (i instructionInfo) IsDir() bool        { return i.dir }
func (i instructionInfo) Sys() any           { return nil }

type instructionDir struct{ body instructionFS }

func (d instructionDir) Close() error               { return nil }
func (d instructionDir) Read([]byte) (int, error)   { return 0, fs.ErrInvalid }
func (d instructionDir) Stat() (fs.FileInfo, error) { return instructionInfo{dir: true}, nil }
func (d instructionDir) ReadDir(n int) ([]fs.DirEntry, error) {
	return []fs.DirEntry{fs.FileInfoToDirEntry(instructionInfo{size: len(d.body)})}, nil
}
