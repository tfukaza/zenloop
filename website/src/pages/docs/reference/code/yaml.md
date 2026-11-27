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
    LoadCompaction reads .zenloop/config.yaml alongside ordinary harness settings,
    applies RootOverrides, and binds the coder's default policy without
    inference. Disabled configuration returns nil. Automatic budgets resolve
    the effective model's input-window metadata at each callback invocation.
    It does not discover agents or skills. Model is not needed when using the
    callback's agent model.

func LoadMCPConfig(ctx context.Context, workingDir string) (code.MCPConfig, error)
    LoadMCPConfig reads construction-time server configuration without resolving
    model options or opening connections. The CLI connects before binding
    agents.

func LoadSession(ctx context.Context, cfg SessionConfig) (out code.SessionSetup, err error)
    LoadSession explicitly loads files and binds configuration before execution.

func NewSession(ctx context.Context, cfg SessionConfig) (*sdk.Session, error)
    NewSession explicitly loads file configuration and creates an idle session.


TYPES

type SessionConfig code.Bindings
    SessionConfig supplies host-owned bindings to file configuration.
```
