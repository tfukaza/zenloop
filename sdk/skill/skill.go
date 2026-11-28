// Package skill defines disk and Go-authored skills, loaded on demand.
package skill

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/resource"
	"io/fs"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/work"
)

// DefaultMaxSkillBytes is the default UTF-8 skill load limit.
const DefaultMaxSkillBytes int64 = 1 << 20

// Definition registers a skill from a path, supplied filesystem, or Go instructions. Files and Scripts belong to the Instructions form; sources
// and implementations remain application-owned and must support concurrent use.
type Definition struct {
	Name         string
	Description  string
	Path         string
	Source       fs.FS
	Instructions string
	Files        fs.FS
	Scripts      []tool.Tool
}

// Catalog holds independently owned metadata in declaration order.
type Catalog struct {
	skills []Definition
	byName map[string]Definition
}

var skillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// NewCatalog validates and snapshots selected skill metadata without reading
// files. Paths retain OS resolution semantics and are read at load time.
func NewCatalog(definitions []Definition) (*Catalog, error) {
	c := &Catalog{skills: make([]Definition, 0, len(definitions)), byName: make(map[string]Definition, len(definitions))}
	for _, definition := range definitions {
		if len(definition.Name) > 64 || !skillName.MatchString(definition.Name) {
			return nil, fmt.Errorf("invalid skill name %q", definition.Name)
		}
		if !utf8.ValidString(definition.Description) || strings.TrimSpace(definition.Description) == "" || utf8.RuneCountInString(definition.Description) > 1024 {
			return nil, fmt.Errorf("skill %q description must contain 1–1024 UTF-8 characters", definition.Name)
		}
		forms := 0
		for _, present := range []bool{definition.Path != "", definition.Source != nil, definition.Instructions != ""} {
			if present {
				forms++
			}
		}
		if forms != 1 {
			return nil, fmt.Errorf("skill %q requires one source", definition.Name)
		}
		if definition.Instructions == "" && (definition.Files != nil || len(definition.Scripts) > 0) {
			return nil, fmt.Errorf("loaded skill cannot supply compiled files or scripts")
		}
		if definition.Instructions != "" && !utf8.ValidString(definition.Instructions) {
			return nil, fmt.Errorf("skill instructions must be UTF-8")
		}
		if definition.Files != nil {
			if _, err := fs.Stat(definition.Files, "SKILL.md"); err == nil {
				return nil, fmt.Errorf("conflicting SKILL.md")
			} else if !isNotExist(err) {
				return nil, err
			}
		}
		registry, err := tool.NewRegistry(definition.Scripts)
		if err != nil {
			return nil, err
		}
		definition.Scripts = nil
		for _, name := range registry.Names() {
			t, _ := registry.Lookup(name)
			definition.Scripts = append(definition.Scripts, t)
		}
		if definition.Path != "" && filepath.Base(definition.Path) != "SKILL.md" {
			return nil, fmt.Errorf("skill %q path must identify SKILL.md", definition.Name)
		}
		if previous, ok := c.byName[definition.Name]; ok {
			return nil, fmt.Errorf("duplicate skill %q: %s and %s", definition.Name, previous.Path, definition.Path)
		}
		c.skills = append(c.skills, definition)
		c.byName[definition.Name] = definition
	}
	return c, nil
}

// Skills returns an independently owned metadata slice.
func (c *Catalog) Skills() []Definition {
	out := append([]Definition(nil), c.skills...)
	for i := range out {
		out[i].Scripts = append([]tool.Tool(nil), out[i].Scripts...)
	}
	return out
}

// LoadTool returns the on-demand loading tool for this catalog.
func (c *Catalog) LoadTool() tool.Tool { return LoadSkill{Catalog: c} }

const (
	LoadSkillName        = "load_skill"
	LoadSkillDescription = "Load skill instructions, resource paths, and compiled script schemas by name. Read references lazily through skills://. Disk skills include their OS directory for CLI scripts. Compiled scripts require the explicitly enabled run_skill_script tool. Loading does not execute scripts or grant permissions."
)

type LoadSkill struct {
	Catalog  *Catalog
	MaxBytes int64
}

// LoadSkillInput identifies the skill to load.
type LoadSkillInput struct {
	Name string `json:"name"`
}

// LoadResult contains the loaded skill instructions and directory.
type LoadResult struct {
	Name         string `json:"name"`
	Directory    string `json:"directory"`
	Instructions string `json:"instructions"`
}

func (l LoadSkill) Run(ctx tool.Context, args LoadSkillInput) (json.RawMessage, error) {

	if l.Catalog == nil {
		return nil, fmt.Errorf("skill catalog is required")
	}
	s, ok := l.Catalog.byName[args.Name]
	if !ok {
		return nil, fmt.Errorf("unknown skill %q", args.Name)
	}
	limit := l.MaxBytes
	if limit == 0 {
		limit = DefaultMaxSkillBytes
	}
	if limit < 1 || limit == math.MaxInt64 {
		return nil, fmt.Errorf("invalid skill read limit")
	}
	resolver := ctx.Resources
	if resolver == nil {
		resolver = resource.New()
		if err := Mount(ctx, resolver, s); err != nil {
			return nil, err
		}
	}
	uri := "skills://" + s.Name + "/SKILL.md"
	body, err := resolver.ReadText(ctx, uri, limit)
	if err != nil {
		return nil, fmt.Errorf("skill %q: %w", s.Name, err)
	}
	paths, err := resolver.Paths("skills://"+s.Name, true)
	if err != nil {
		return nil, err
	}
	out := LoadResult{Name: s.Name, Instructions: body}
	if s.Path != "" {
		out.Directory = skillDirectory(s.Path)
	}
	var scripts []map[string]any
	for _, t := range s.Scripts {
		d := t.Definition()
		if d.DescriptionCallback != nil {
			d.Description, err = d.DescriptionCallback(tool.DescriptionContext{Context: ctx.Context, Agent: ctx.Agent.Clone()})
			if err != nil {
				return nil, fmt.Errorf("script %q description: %w", d.Name, err)
			}
		}
		options := tool.Execution(t)
		mode := "foreground_only"
		if options.Mode == tool.BackgroundOnly {
			mode = "background_only"
		} else if options.Mode == tool.ModelChoice {
			mode = "model_choice"
		}
		lifetime := "session"
		if options.Lifetime == work.TaskLifetime {
			lifetime = "task"
		}
		policy := map[string]any{"mode": mode, "lifetime": lifetime, "timeout": options.Timeout.String()}
		scripts = append(scripts, map[string]any{"name": d.Name, "description": d.Description, "parameters": d.Parameters, "output_schema": d.OutputSchema, "execution": policy})
	}
	return json.Marshal(struct {
		LoadResult
		URI       string           `json:"uri"`
		Paths     []string         `json:"paths"`
		Scripts   []map[string]any `json:"scripts"`
		Truncated bool             `json:"truncated"`
	}{out, uri, boundedPaths(paths), scripts, len(paths) > 1000})
}

// skillDirectory preserves symlink/.. components in resource bases.
func skillDirectory(name string) string {
	i := strings.LastIndexAny(name, `/\`)
	if i < 0 {
		return "."
	}
	if i == 0 {
		return name[:1]
	}
	return name[:i]
}

func isNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }
func boundedPaths(paths []string) []string {
	if len(paths) > 1000 {
		return paths[:1000]
	}
	return paths
}

// Mount registers one skill's directory in a resource catalog.
func Mount(ctx tool.Context, resolver *resource.FS, s Definition) error {
	prefix := "skills://" + s.Name
	if s.Source != nil {
		return resolver.Mount(ctx, prefix, s.Source)
	}
	if s.Path != "" {
		if ctx.Files == nil {
			return fmt.Errorf("skill loading requires a session filesystem")
		}
		source, err := resource.WorkspaceDisk(ctx.Files, skillDirectory(s.Path))
		if err != nil {
			return err
		}
		err = resolver.Mount(ctx, prefix, source)
		if errors.Is(err, fs.ErrNotExist) {
			return resolver.ReserveFile(prefix+"/SKILL.md", source, "SKILL.md")
		}
		return err
	}
	body := "---\nname: " + s.Name + "\ndescription: " + strconv.Quote(s.Description) + "\n---\n" + s.Instructions
	if err := resolver.Mount(ctx, prefix, instructionFS(body)); err != nil {
		return err
	}
	return resolver.Mount(ctx, prefix, s.Files)
}
