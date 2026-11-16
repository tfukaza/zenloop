---
layout: ../../../../layouts/Docs.astro
title: "sdk/skill API"
---

# sdk/skill API


Import `github.com/tfukaza/zenloop/sdk/skill`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/skill)

```go
package skill // import "github.com/tfukaza/zenloop/sdk/skill"

Package skill holds file-based Agent Skills metadata and loads selected files on
demand.

CONSTANTS

const (
	LoadSkillName        = "load_skill"
	LoadSkillDescription = "Load the complete SKILL.md and directory of an available skill by name. When a listed skill is relevant, load it and follow its instructions. The returned directory is absolute or relative to the session working directory. Resolve resource paths relative to that directory; use available read and bash tools for references and scripts. Loading does not execute scripts or grant permissions."
)
const DefaultMaxSkillBytes int64 = 1 << 20
    DefaultMaxSkillBytes is the default UTF-8 skill load limit.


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
	Name        string
	Description string
	Path        string
}
    Definition identifies a file-based skill using parsed metadata and a
    relative or absolute SKILL.md path. Instructions are never stored in this
    value.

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
    zenloop:input-schema schemas/load_skill.input.json zenloop:output-schema
    schemas/load_skill.output.json

func (t LoadSkill) Definition() tool.Definition

func (t LoadSkill) Execute(ctx tool.Context, raw json.RawMessage) (json.RawMessage, error)

func (l LoadSkill) Run(ctx tool.Context, args LoadSkillInput) (json.RawMessage, error)

type LoadSkillInput struct {
	Name string `json:"name"`
}
    LoadSkillInput identifies the skill to load.
```
