// Package skill holds file-based Agent Skills metadata and loads selected files on demand.
package skill

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/tool"
)

// DefaultMaxSkillBytes is the default UTF-8 skill load limit.
const DefaultMaxSkillBytes int64 = 1 << 20

// Definition identifies a file-based skill using parsed metadata and a
// relative or absolute SKILL.md path. Instructions are never stored in this value.
type Definition struct {
	Name        string
	Description string
	Path        string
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
		if filepath.Base(definition.Path) != "SKILL.md" {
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
func (c *Catalog) Skills() []Definition { return append([]Definition(nil), c.skills...) }

// LoadTool returns the on-demand loading tool for this catalog.
func (c *Catalog) LoadTool() tool.Tool { return LoadSkill{Catalog: c} }

const (
	LoadSkillName        = "load_skill"
	LoadSkillDescription = "Load the complete SKILL.md and directory of an available skill by name. When a listed skill is relevant, load it and follow its instructions. The returned directory is absolute or relative to the session working directory. Resolve resource paths relative to that directory; use available read and bash tools for references and scripts. Loading does not execute scripts or grant permissions."
)

// zenloop:input-schema schemas/load_skill.input.json
// zenloop:output-schema schemas/load_skill.output.json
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
	if ctx.Files == nil {
		return nil, fmt.Errorf("skill loading requires a session filesystem")
	}
	body, err := ctx.Files.ReadText(ctx, s.Path, limit)
	if err != nil {
		return nil, fmt.Errorf("skill %q: %w", s.Name, err)
	}
	return json.Marshal(LoadResult{Name: s.Name, Directory: skillDirectory(s.Path), Instructions: body})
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
