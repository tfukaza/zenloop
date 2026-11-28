# Phase 3: Coding-harness discovery and file definitions

Status: implemented. [Plan index](../../plans/tools-subagents-todo.md).
This is the third step of the agent-definition refactor, separate from the broader
future OS-isolation phase 3 in the security roadmap.

## Baseline configuration and discovery

The coding harness discovers this fixed layout beneath its working directory:

```text
.agent/
    config.yaml
    subagent/
        reviewer.md
        tester.md
    skills/
        coding-guidelines/
            SKILL.md
```

`.agent/config.yaml` is the shared harness baseline; there is no `defaults`
section. The root uses that baseline followed by root-only Go/CLI overrides.
File-defined children inherit the baseline and apply their own settings, never
their parent's settings or the root's CLI overrides. Name and description identify
each agent; child files must supply their own nonblank metadata.

```yaml
name: coder
model:
  provider: anthropic
  id: your-model-id
system_prompt: |
  Implement the requested change and validate the result.
tools: [read, write, bash]
skills: [coding-guidelines]
subagents: [reviewer, tester]
limits:
  max_model_calls: 32
  max_concurrent_tools: 4
  model_timeout: 120s
  tool_timeout: 60s
```

The built-in baseline enables `read`, `write`, and `bash`, uses the
existing helpful-agent prompt and execution limits, and selects no skills or
subagents. Missing `config.yaml` retains that baseline. No model ID is invented;
a selected agent needs one from configuration or, for the root only, an override.

Model and limit fields merge individually. Supplied lists replace inherited
lists; `[]` clears a selection. These rules apply to `subagents` too, so a terminal
specialist should explicitly use `subagents: []` when the baseline selects children.

## File-defined specialists and skills

`.agent/subagent/reviewer.md`:

```markdown
---
name: reviewer
description: Reviews code for correctness and security.
tools: [read]
subagents: [tester]
---

Review the supplied code for correctness and security.
```

`.agent/subagent/tester.md`:

```markdown
---
name: tester
description: Tasks focused tests and reports failures.
skills: []
subagents: []
---

Task relevant tests and report the results clearly.
```

Direct `.md` entries are scanned; nested directories and other extensions are not.
Identity comes from case-sensitive frontmatter names. A nonblank Markdown body
replaces the baseline system prompt; an absent or whitespace-only body inherits
it. `system_prompt` is not accepted in child frontmatter. This is a familiar file
envelope, not a compatibility adapter for other harnesses' fields or tool names.

Root and child `subagents` names resolve only against discovered file definitions.
Cycles and shared references resolve to reusable SDK definition pointers. Go
subagents remain direct references and may be appended by application code after
loading; their names do not enter file lookup.

Skills remain files. The harness parses metadata from
`.agent/skills/<name>/SKILL.md`; an agent's `skills` list selects what it receives.
Only selected metadata reaches the SDK prompt. Bodies load through `load_skill`
on demand, with the existing UTF-8/read bounds and session filesystem confinement.
There are no instruction strings or loading callbacks in a skill definition.

## Go construction and customization

The public harness API is:

```go
type ModelCallback func(context.Context, ModelDefinition) (model.Model, error)

type SessionConfig struct {
    WorkingDir     string
    TranscriptDir  string
    RootOverrides  AgentOverrides
    Model          model.Model
    ConfigureModel ModelCallback
    Subagents      []*sdk.Agent
}

func LoadSession(context.Context, SessionConfig) (sdk.SessionConfig, error)
func NewSession(context.Context, SessionConfig) (*sdk.Session, error)
func ReloadSession(context.Context, *sdk.Session, SessionConfig) error
```

The harness binds YAML model selections internally using the compiled adapters.
An untagged build includes all adapters; provider tags restrict the set. A single
compiled provider is inferred when the YAML descriptor omits one. `Model` is an
optional root-only Go override, and `ConfigureModel` is an optional custom binding
callback for remaining selected definitions. Neither is required for YAML loading.
No model inference occurs during loading.

`AgentOverrides` distinguishes omitted settings from explicit values, including
empty strings and lists. `ModelDefinition` carries provider, ID, base URL, and
output-token limit. Each selected file definition is bound once.

With a configured model in `.agent/config.yaml` and the provider's API-key
environment variable, this complete function needs no model factory:

```go
package example

import (
    "context"

    "github.com/tfukaza/zenloop/code"
    "github.com/tfukaza/zenloop/sdk"
)

func RunHarness(ctx context.Context, workingDir string) (sdk.TaskResult, error) {
    session, err := code.NewSession(ctx, code.SessionConfig{WorkingDir: workingDir})
    if err != nil {
        return sdk.TaskResult{}, err
    }
    defer session.Close(context.Background())
    run, err := session.Start("Explain how this project is organized.")
    if err != nil {
        return sdk.TaskResult{}, err
    }
    return run.Wait(ctx)
}
```

For callbacks or compiled subagents, call `LoadSession` first, customize its SDK
configuration, then construct the SDK session:

```go
config, err := code.LoadSession(ctx, options)
if err != nil { return err }
config.Root.Callbacks.SystemPrompt = customPrompt
// Set options.Subagents before LoadSession to preserve helpers across reloads.
session, err := sdk.NewSession(ctx, config)
```

A non-nil Go prompt callback overrides resolved static text, including when it
returns empty text. `LoadSession` closes its temporary discovery filesystem on
every path. `sdk.NewSession` owns the separate runtime filesystem. File edits do
not change the returned definitions; skill instruction reads still observe files
at load time. Use `code.ReloadSession` to explicitly reload files, or `Session.Update`
to patch Go configuration. There are no automatic file watchers.

## CLI, validation, and scope

```sh
bin/zenloop run --cwd /path/to/project --prompt 'Summarize this project.'
```

The CLI discovers configuration automatically and retains `--cwd`, transcript and
output options, and root-only provider/model/prompt/tool/limit overrides.
`--config` and `--skills-dir` were removed; there are no alternate discovery-path
options. A single compiled provider is inferred when a selected descriptor omits
its provider. Model IDs are explicit, and root flags do not provide child defaults.

Missing discovery directories are permitted. Present malformed files, duplicate
names, invalid explicit settings, and unresolved names are errors, including in
unselected files. Models and tools are bound only for the selected graph. All
reads use the confined workspace helper, with no ancestor or home-directory
searches. Root/agent files have the default 1 MiB read limit; agent frontmatter
has the existing 64 KiB limit. Unsupported configuration fields, including
`defaults`, `working_dir`, `transcript_dir`, and `skill_dirs`, are rejected.
Working directory and transcript location remain host session settings.

The SDK remains independent of discovery and YAML. Existing phase 2 graph
validation and prompt sections are unchanged. Loading creates no runtime children,
roster entries, delegation tools, or inference calls. Subagent execution, messaging,
and OS isolation remain future work. Normal test review, code review, and repository
validation apply to this implementation.

## Explicit reloads

`code.ReloadSession(ctx, session, options)` reloads the same working directory,
validates the full update, and publishes it for the next model turn. A failed
reload leaves the current configuration intact. It preserves Go callbacks, and
reapplies `RootOverrides`, the optional root `Model`, and compiled helpers from
`options.Subagents`. Pass those host options again on each reload. File lists are
authoritative; helpers appended manually to a loaded definition are not tracked.
Transcript destinations remain construction-only. Reloading does not watch files,
restart the agent, or create runtime subagents.
