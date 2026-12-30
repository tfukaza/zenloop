---
slug: sdk/skills
api: sdk/skill
aliases:
  - sdk/guides/skills
---

# Skills

A skill gives an agent a set of instructions and supporting files for a task. Register disk-backed or bundled skills on the agent. The model can discover permitted skills and load their instructions when needed. Skill files remain available through the agent's resource namespace.

## Skill APIs

| API or setting | Behavior |
| --- | --- |
| `Agent.Skills` | Assigns skill definitions to one agent. |
| `skill.Definition` | Takes a `Path` to `SKILL.md`, a filesystem `Source`, or inline `Instructions` with optional `Files` and `Scripts`. |
| `load_skill` | Lists permitted skills when called with an empty object, or loads a named skill's instructions and resource list. |
| `skills://` / `docs://` | Read-only namespaces for skill resources and agent documentation. |
| `skill.Dispatcher` | Enables `run_skill_script` for explicitly selected compiled scripts. |
| `skills:` in Code | Assigns disk skills from `.agents/skills/`. An empty list clears inherited skills. |

## Go authoring

Register disk skills using `skill.Definition{Name, Description, Path}`, or define
instructions in Go:

```go
//go:embed resources docs
var bundled embed.FS

files, err := fs.Sub(bundled, "resources")
if err != nil { return err }
docs, err := fs.Sub(bundled, "docs")
if err != nil { return err }
agent := &sdk.Agent{
    Parameters: agentctx.AgentParameters{Model: selectedModel},
    Docs: docs,
    Skills: []skill.Definition{{
        Name: "review", Description: "Review a change.",
        Instructions: "Read references/checklist.md and use the check script.",
        Files: files,
        Scripts: []tool.Tool{checkTool},
    }},
    Tools: []tool.Tool{filetools.ReadFile{}, skill.Dispatcher{}},
}
```

Supply exactly one of `Path`, `Source`, or `Instructions`. A filesystem `Source`
must contain `SKILL.md` at its root. Inline instructions can supply `Files` and
compiled `Scripts`. Disk skills use the directory containing their `SKILL.md`.
A Go-defined skill gets a virtual `SKILL.md`; supplying another in `Files` is an
error. Script names are scoped to their skill and use ordinary tool definitions,
input/output validation, and execution policy.

`//go:embed` puts file bytes in the executable. An `fs.FS` alone does not embed
anything: `os.DirFS` reads external files at runtime. Metadata and schemas are
snapshotted; file sources and implementations remain application-owned and must
support concurrent reads/calls. Code hosts can supply `Bindings.Skills` and
`Bindings.Docs`; registrations and catalogs are still per agent.

See the provider-free [bundled example](../../../../../sdk/examples/bundled-skills/main.go).
It runs from an unrelated working directory after its source resources are removed.

## Namespaces and tools

`skills://<name>/...` contains the permitted skill directory. `skills://` lists
available skill names. `docs://...` merges the agent's registered docs with disk
docs. Distinct duplicate skill sources and conflicting docs paths are errors.
Each agent owns its membership snapshot; disk bytes remain live. See
[reloads](../../../code/03-reference/02-project/02-configuration-reloads.md) for membership refresh.

`read`, `glob`, and `search` accept both schemes and return canonical URI paths.
`read` also lists directories. Existing byte/result limits and pagination apply;
reload invalidates namespace cursors. Namespaces reject traversal and escaping
file symlinks; directory symlinks are unsupported. `write` and `edit` reject
namespace paths. These capability rules do not sandbox ordinary OS paths or Bash.

`load_skill({})` lists the available skill names and descriptions.
`load_skill({"name":"review"})` is available when permitted skills exist. It returns
instructions, a URI, bounded resource path listings, compiled script schemas and
execution policies, and an OS directory for disk skills. Reference bodies remain
lazy. Ordinary disk scripts use their documented CLI through Bash.

Compiled execution is explicitly opt-in. Developers must add
`skill.Dispatcher{}` to selected tools. Code hosts register it through
`Bindings.Tools` and select `run_skill_script`. It is exposed only while accessible
compiled scripts exist; disk scripts never enable it.

```json
{"skill":"review","script":"check","arguments":{"target":"."}}
```

Script resolution and validation happen before scheduling. Background scripts use
the same work handles, hooks, limits, cancellation, and waiting tools as ordinary
tools. Model-choice scheduling fields belong inside `arguments`. Loading a skill
is not required before invoking an already-known script.

Startup Go-defined skills advertise names/descriptions. Disk skills and docs add
short namespace notices. Bodies, references, and script schemas are never injected
into system prompts. Later registrations do not expand the startup description
list, and application prompt callbacks are preserved.

`SKILL.md` frontmatter is the only YAML the SDK parses. Agent, team, and workflow
files are read by the optional `code/yaml` adapter. Neither discovery nor loading
performs inference.

## Run a file-backed skill

From the repository root, set `OPENAI_API_KEY` and run this example. The agent loads a review checklist during a real model request. Use the [checklist](../../../../../sdk/examples/guide-skills/SKILL.md) as a starting point.

```sh
go run ./sdk/examples/guide-skills
```

[Example source](../../../../../sdk/examples/guide-skills/main.go).
