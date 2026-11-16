---
layout: ../../../../layouts/Docs.astro
title: "code/yaml API"
---

# code/yaml API


Import `github.com/tfukaza/zenloop/code/yaml`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/code/yaml)

```go
package yaml // import "github.com/tfukaza/zenloop/code/yaml"

Package yaml loads Zenloop Code configuration from the optional .agent layout.

FUNCTIONS

func DiscoverSkills(ctx context.Context, files *workspace.FS, roots []string) ([]skill.Definition, error)
    DiscoverSkills reads bounded frontmatter from explicit relative or absolute
    roots. Relative roots resolve from the session working directory. Skill
    bodies remain unread until the loading tool is invoked.

func Load(ctx context.Context, workingDir string) (code.Config, error)
    Load reads YAML and file catalogs into a Go configuration without binding
    models.

func LoadClientDefinitions(ctx context.Context, workingDir string) (connection map[string]code.ClientDefinition, err error)
    LoadClientDefinitions validates client declarations without constructing
    clients or reading secrets.

func LoadCompaction(ctx context.Context, cfg SessionConfig) (callback sdk.ManageContextCallback, err error)
    LoadCompaction reads .agent/config.yaml alongside ordinary harness settings,
    applies RootOverrides, and binds the coder's default policy without
    inference. Disabled configuration returns nil. Automatic budgets resolve
    the effective model's input-window metadata at each callback invocation.
    It does not discover agents or skills. Model is not needed when using the
    callback's agent model.

func LoadSession(ctx context.Context, cfg SessionConfig) (out code.SessionSetup, err error)
    LoadSession explicitly loads files and binds configuration before execution.

func NewSession(ctx context.Context, cfg SessionConfig) (*sdk.Session, error)
    NewSession explicitly loads file configuration and creates an idle session.

func RefreshCatalogsTool(cfg SessionConfig) tool.Tool
    RefreshCatalogsTool returns an optional, foreground-only tool for any
    agent. It reads the session's fixed .agent directories and queues only
    catalog changes. Host model resolvers, connection overrides, and sandbox
    implementations are retained; maps and slices are copied. Root overrides and
    the root model are not inherited by newly loaded children. No files are read
    until the tool is called.

func ReloadSession(ctx context.Context, session *sdk.Session, cfg SessionConfig) (*sdk.OperationHandle, error)
    ReloadSession reloads the harness files and queues one root update.
    Go callbacks other than the harness-managed ManageContext survive reloads.
    RootOverrides, ManageContext, Model, and compiled Subagents must be supplied
    again to retain those host overrides. It never reopens session filesystem or
    transcript resources. TranscriptDir is ignored, and changes take effect at
    the next completion boundary.


TYPES

type SessionConfig code.Bindings
    SessionConfig supplies host-owned bindings to file configuration.
```
