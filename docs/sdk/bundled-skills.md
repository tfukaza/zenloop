# Skill registration

Author skills using disk SKILL.md files or Go instructions, embedded files, and compiled scripts. Agents access per-agent resources through skills:// and docs://; compiled script execution requires explicit tool selection.

For a runnable file-backed example, see [Add a skill](skill-guide.md).

Skills and docs use one interface across disk files and compiled resources.
SDK recipes supply their skill definitions through `Agent.Skills`. Code YAML
registers disk skills from `.agents/skills/<name>/SKILL.md` and uses each agent's
inherited `skills:` list to assign skills. An explicit `skills: []` clears the
list. Policy can further restrict the assignments. Code uses `.zenloop/docs/`
as its disk documentation root.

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
    Tools: []tool.Tool{builtin.ReadFile{}, sdk.RunSkillScriptTool()},
}
```

Exactly one of `Path` and `Instructions` is required. Go-defined skills can supply
`Files` and compiled `Scripts`; disk skills use their containing directory.
A Go-defined skill gets a virtual `SKILL.md`; supplying another in `Files` is an
error. Script names are scoped to their skill and use ordinary tool definitions,
input/output validation, and execution policy.

`//go:embed` puts file bytes in the executable. An `fs.FS` alone does not embed
anything: `os.DirFS` reads external files at runtime. Metadata and schemas are
snapshotted; file sources and implementations remain application-owned and must
support concurrent reads/calls. Code hosts can supply `Bindings.Skills` and
`Bindings.Docs`; registrations and catalogs are still per agent.

See the provider-free [bundled example](../../sdk/examples/bundled-skills/main.go).
It runs from an unrelated working directory after its source resources are removed.

## Namespaces and tools

`skills://<name>/...` contains the permitted skill directory. `skills://` lists
available skill names. `docs://...` merges the agent's registered docs with disk
docs. Distinct duplicate skill sources and conflicting docs paths are errors.
Each agent owns its membership snapshot; disk bytes remain live. See
[reloads](catalog-refresh.md) for membership refresh.

`read`, `glob`, and `search` accept both schemes and return canonical URI paths.
`read` also lists directories. Existing byte/result limits and pagination apply;
reload invalidates namespace cursors. Namespaces reject traversal and escaping
file symlinks; directory symlinks are unsupported. `write` and `edit` reject
namespace paths. These capability rules do not sandbox ordinary OS paths or Bash.

`load_skill({"name":"review"})` is available when permitted skills exist. It returns
instructions, a URI, bounded resource path listings, compiled script schemas and
execution policies, and an OS directory for disk skills. Reference bodies remain
lazy. Ordinary disk scripts use their documented CLI through Bash.

Compiled execution is explicitly opt-in. Developers must add
`sdk.RunSkillScriptTool()` to selected tools. Code hosts register it through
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

The SDK's skill-frontmatter parser uses YAML; harness configuration remains in the
optional `code/yaml` adapter. Neither discovery nor loading performs inference.
