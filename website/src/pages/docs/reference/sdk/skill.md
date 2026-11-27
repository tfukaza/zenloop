---
layout: ../../../../layouts/Docs.astro
title: "sdk/skill API"
---

# sdk/skill API


Import `github.com/tfukaza/zenloop/sdk/skill`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/skill)

```go
package skill // import "github.com/tfukaza/zenloop/sdk/skill"

Package skill defines disk and Go-authored skills, loaded on demand.

CONSTANTS

const (
	LoadSkillName        = "load_skill"
	LoadSkillDescription = "Load skill instructions, resource paths, and compiled script schemas by name. Read references lazily through skills://. Disk skills include their OS directory for CLI scripts. Compiled scripts require the explicitly enabled run_skill_script tool. Loading does not execute scripts or grant permissions."
)
const DefaultMaxSkillBytes int64 = 1 << 20
    DefaultMaxSkillBytes is the default UTF-8 skill load limit.


FUNCTIONS

func Mount(ctx tool.Context, resolver *resource.FS, s Definition) error
    Mount registers one skill's directory in a resource catalog.


TYPES

type Catalog struct {
	// Has unexported fields.
}
    Catalog holds independently owned metadata in declaration order.

func NewCatalog(definitions []Definition) (*Catalog, error)
    NewCatalog validates and snapshots selected skill metadata without reading
    files. Paths retain OS resolution semantics and are read at load time.

func (c *Catalog) LoadTool() tool.Tool
    LoadTool returns the on-demand loading tool for this catalog.

func (c *Catalog) Skills() []Definition
    Skills returns an independently owned metadata slice.

type Definition struct {
	Name         string
	Description  string
	Path         string
	Instructions string
	Files        fs.FS
	Scripts      []tool.Tool
}
    Definition registers one disk or Go-defined skill. Path and Instructions
    are mutually exclusive. Files and Scripts belong to the Instructions form;
    sources and implementations remain application-owned and must support
    concurrent use.

func Discover(ctx context.Context, files *workspace.FS, root string) ([]Definition, error)
    Discover reads bounded skill metadata from immediate children of root.
    Missing roots are valid; instruction bodies remain lazy.

func ParseMetadata(r io.Reader, path string) (Definition, error)
    ParseMetadata reads bounded SKILL.md frontmatter.

type Dispatcher struct{ Catalog *Catalog }
    Dispatcher is bound to an agent's permitted compiled skills at registration.

func (d Dispatcher) Definition() tool.Definition

func (d Dispatcher) Execute(c tool.Context, raw json.RawMessage) (tool.Result, error)

func (d Dispatcher) PrepareInvocation(raw json.RawMessage) (tool.PreparedCall, error)

func (Dispatcher) RequiresForeground() bool
    RequiresForeground prevents overriding the dispatcher; target scripts own
    scheduling.

type LoadResult struct {
	Name         string `json:"name"`
	Directory    string `json:"directory"`
	Instructions string `json:"instructions"`
}
    LoadResult contains the loaded skill instructions and directory.

type LoadSkill struct {
	Catalog  *Catalog
	MaxBytes int64
}

func (LoadSkill) ConfigureDefinition(d *tool.Definition)
    ConfigureDefinition supplies the explicit validation contract for LoadSkill.

func (t LoadSkill) Definition() tool.Definition

func (t LoadSkill) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error)

func (l LoadSkill) Run(ctx tool.Context, args LoadSkillInput) (json.RawMessage, error)

type LoadSkillInput struct {
	Name string `json:"name"`
}
    LoadSkillInput identifies the skill to load.
```
