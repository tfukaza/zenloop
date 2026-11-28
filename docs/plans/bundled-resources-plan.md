# Bundled skills, documentation, and resource reloads

Status: proposed design, saved 2026-11-15. Not implemented. Recheck current APIs before implementation; unrelated work may have changed the repository since this discussion.

## Go authoring API

Extend `skill.Definition`, keeping registration on `sdk.Agent.Skills`:

```go
type Definition struct {
    Name        string
    Description string

    // Disk-backed skill.
    Path string

    // Go-defined skill.
    Instructions string
    Files        fs.FS
    Scripts      []tool.Tool
}
```

- Use either `Path` or `Instructions`; reject ambiguous definitions.
- `Files` is optional and rooted at the skill directory. It can contain references, assets, and ordinary scripts.
- For Go-defined skills, generate `SKILL.md` from metadata and instructions. Reject a conflicting `SKILL.md` in `Files`.
- `Scripts` contains compiled implementations using the existing tool API. Names, descriptions, schemas, and execution policies come from those tools.
- Snapshot metadata and schemas; retain `fs.FS` and tool implementations as application-owned, immutable sources. Compiled resources are not replaced by disk reloads.

Add `Docs fs.FS` to `sdk.SessionConfig`. Its root maps directly to `docs://`. Existing system-prompt strings and callbacks already support compiling prompts into the binary.

### Compiling reference files

`fs.FS` supplies access; Go's `//go:embed` supplies bundling. For example, a skill package containing `resources/references/schema.md` and `resources/assets/template.csv` can define:

```go
package reports

import (
    "embed"
    "io/fs"

    "github.com/tfukaza/zenloop/sdk/skill"
)

//go:embed resources
var resources embed.FS

func Definition() skill.Definition {
    files, err := fs.Sub(resources, "resources")
    if err != nil {
        panic(err)
    }
    return skill.Definition{
        Name:         "reports",
        Description:  "Analyze sales reports.",
        Instructions: "Read references/schema.md before analyzing reports.",
        Files:        files,
    }
}
```

Register `reports.Definition()` and run ordinary `go build`. The binary contains the reference files; `skills://reports/references/schema.md` resolves to `files.Open("references/schema.md")`. No extraction or source directory is needed at runtime. Passing `os.DirFS` instead reads external files and does not bundle them. Compiled scripts are linked Go tool implementations, not embedded Go source executed at runtime.

## Namespaces and filesystem tools

Support exactly two schemes:

| Namespace | Sources |
|---|---|
| `skills://<name>/…` | Registered skills plus automatically discovered `./skills/<name>/SKILL.md` |
| `docs://<path>` | Go-registered documentation plus `./docs/` |

- Resolve directories from `SessionConfig.WorkingDir`, defaulting to process cwd.
- Discover immediate skill directories at startup; apply existing agent skill selection and policy.
- Keep skills agent-specific and docs shared across the session.
- Merge directory listings; reject duplicate skill names, conflicting document paths, and file/directory conflicts. Identify both sources in errors.
- Missing disk roots are allowed. Invalid discovered skills fail initialization or reload.
- Namespace membership changes only on explicit reload. Existing disk-file reads retain their current read-at-access behavior.
- Reject namespace traversal and symlink escapes. Both namespaces are read-only, including disk-backed entries.

Update `read`, `glob`, and `search` to support both schemes, preserve URI paths in results, and retain existing limits and pagination. Extend `read` to return sorted, bounded directory listings. `write` and `edit` return explicit read-only errors for these schemes. Bash continues accepting ordinary OS paths.

Introduce a shared read-resource resolver, exposed as `tool.Context.Resources`, for built-in tools and application scripts. Keep `tool.Context.Files` and `Session.Files()` as the existing host-filesystem API. The resolver handles URI reads and delegates ordinary paths to that filesystem.

## Skill loading, execution, and prompts

`load_skill(name)` returns:

- Name, instructions, and canonical `skills://<name>/` directory.
- Reference, asset, and ordinary-script paths, without loading their contents.
- Compiled script names, descriptions, input/output schemas, and execution policies.
- The backing filesystem directory for disk skills, so ordinary scripts remain executable through Bash.

Expose compiled execution through `run_skill_script`:

```json
{
  "skill": "reports",
  "script": "summarize",
  "arguments": {
    "input": "sales.csv",
    "background": true
  }
}
```

Resolve the invocation to the selected tool before scheduling. Reuse normal validation, callbacks, timeouts, concurrency limits, work lifetimes, background handles, cancellation, and error handling. A model-choice script's scheduling arguments remain inside `arguments`, matching its advertised schema. Scripts remain scoped to their skill and are not independently advertised as top-level tools.

Append short framework-owned system-prompt guidance whenever a namespace has visible content:

- Skills: explain `skills://`, `load_skill`, and compiled-script invocation when available.
- Docs: explain listing, reading, and searching `docs://`.

Preserve user system-prompt callbacks and avoid injecting document or reference contents. Update notices after successful reloads; omit guidance for empty namespaces.

## Reload API and tool cleanup

Replace `refresh_catalogs` with three explicitly enabled tools and corresponding Go methods:

```go
func (s *Session) ReloadSkills(context.Context) (*OperationHandle, error)
func (s *Session) ReloadDocs(context.Context) (*OperationHandle, error)
func (s *Session) Reload(context.Context) (*OperationHandle, error)
```

- `reload_skills`: rescan all invoking-agent disk skills; add/remove entries while preserving compiled skills and capability restrictions.
- `reload_docs`: rescan shared disk docs while preserving compiled docs.
- `reload`: reload root file-defined settings, prompts, skills, subagent definitions, and shared docs. Existing child instances and running work retain their configuration.
- Tools accept `{}`, queue changes for the next safe tool-batch boundary, and return `{"status":"queued"}`. Go callers receive an operation handle.
- Validate before publishing; failure preserves previous catalogs/configuration and produces error feedback. Full reload publishes its changes atomically.

Keep YAML outside `sdk` through an optional host callback:

```go
type ReloadConfigCallback func(
    ctx context.Context,
    currentRoot *Agent,
) (AgentUpdate, error)
```

Register it as `SessionConfig.ReloadConfig`. The callback receives an owned root-definition snapshot. The YAML harness supplies the existing file-loading behavior, preserving host overrides and compiled definitions. Without it, `Reload` reloads disk resource catalogs only.

Remove the superseded `RefreshCatalogsTool` and `codeyaml.ReloadSession` APIs and update callers. Preserve `.agents/skills` support alongside the new `./skills` convention; registering the same physical skill twice is deduplicated, while distinct sources sharing a name fail. MCP reload remains future work.

## Validation

Use the `maintain-tests` workflow: review concrete behavioral tests before implementation, then obtain independent implementation review.

Cover:

- An executable using embedded docs, instructions, references, and compiled scripts with no source directories present.
- Disk/embedded namespace merging, empty roots, conflicts, traversal, read-only errors, listings, search, and pagination.
- Agent-specific skill visibility and shared documentation.
- Lazy references, accurate script schemas, invalid arguments, and unknown scripts.
- Foreground/background script execution, callbacks, cancellation, limits, and work lifetimes.
- Conditional prompt guidance with static and callback system prompts.
- Explicit reload adding/removing disk entries, preserving compiled content, atomic failure, and root-only configuration changes.
- Existing filesystem behavior and `.agent` discovery/reload behavior.

Run focused tests, then repository race tests, vet, CLI build checks, and example builds. Update SDK/harness documentation and add one embedded-resource example.
