// Package skill defines disk and Go-authored skills, loaded on demand.
package skill

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/tool"
)

// DefaultMaxSkillBytes is the default UTF-8 skill load limit.
const DefaultMaxSkillBytes int64 = 1 << 20

// skillFile names the instructions file at the root of every skill directory.
const skillFile = "SKILL.md"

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
	skills []*catalogSkill
	byName map[string]*catalogSkill
}

type catalogSkill struct {
	Definition
	scripts *tool.Registry
}

var skillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// NewCatalog validates and snapshots selected skill metadata without reading
// files. Paths retain OS resolution semantics and are read at load time.
func NewCatalog(definitions []Definition) (*Catalog, error) {
	c := &Catalog{skills: make([]*catalogSkill, 0, len(definitions)), byName: make(map[string]*catalogSkill, len(definitions))}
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
			if _, err := fs.Stat(definition.Files, skillFile); err == nil {
				return nil, fmt.Errorf("conflicting " + skillFile)
			} else if !errors.Is(err, fs.ErrNotExist) {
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
		if definition.Path != "" && filepath.Base(definition.Path) != skillFile {
			return nil, fmt.Errorf("skill %q path must identify "+skillFile, definition.Name)
		}
		if previous, ok := c.byName[definition.Name]; ok {
			return nil, fmt.Errorf("duplicate skill %q: %s and %s", definition.Name, previous.Path, definition.Path)
		}
		entry := &catalogSkill{Definition: definition, scripts: registry}
		c.skills = append(c.skills, entry)
		c.byName[definition.Name] = entry
	}
	return c, nil
}

// Skills returns an independently owned metadata slice.
func (c *Catalog) Skills() []Definition {
	if len(c.skills) == 0 {
		return nil
	}
	out := make([]Definition, len(c.skills))
	for i, skill := range c.skills {
		out[i] = skill.Definition
		out[i].Scripts = append([]tool.Tool(nil), skill.Scripts...)
	}
	return out
}

// LoadTool returns the on-demand loading tool for this catalog.
func (c *Catalog) LoadTool() tool.Tool { return LoadSkill{Catalog: c} }
