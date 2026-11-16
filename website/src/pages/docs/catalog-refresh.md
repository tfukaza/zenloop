---
layout: ../../layouts/Docs.astro
title: "Catalog refresh"
---

# Catalog refresh


## Refreshing skills and subagents

Root-file examples containing agent settings belong under `root:` (or `defaults:`
when inherited by children). Subagent Markdown frontmatter remains unwrapped.
See [configuration APIs](/docs/harness/embedding/) for the complete document format.

`refresh_catalogs` lets the invoking agent select file-based subagents and skills
written or edited during a session. It is optional and always runs in the
foreground. It queues an update without waiting for its own active task.

## Configuration

Enable it in `.agent/config.yaml`, or a subagent's YAML frontmatter:

```yaml
tools: [read, write, refresh_catalogs, wait_agent]
```

It is not part of the default tool set. Each file-defined child chooses or inherits
its own tools as usual. Files use the existing formats:

- `.agent/subagent/NAME.md`: YAML frontmatter and a Markdown system prompt.
- `.agent/skills/NAME/SKILL.md`: skill metadata followed by on-demand instructions.

SDK applications can register the same tool without loading the root from YAML:

```go
definition := &sdk.Agent{
    Name: "coder",
    Parameters: agentctx.AgentParameters{Model: client},
    Tools: []tool.Tool{
        builtin.ReadFile{},
        builtin.WriteFile{},
        codeyaml.RefreshCatalogsTool(codeyaml.SessionConfig{
            ResolveModel: selectChildModel,
        }),
    },
}
```

Use `sdk.NewSession` with that definition as `Root` and the desired `WorkingDir`.
`selectChildModel` has the existing `code.ResolveModelCallback` signature; omit it to use
compiled provider adapters. The tool borrows the session filesystem and retains
the host's model selector, credential sources, shell environment selection, and
sandbox. Constructing it performs no discovery or inference.

## Tool arguments

```json
{
  "subagents": ["reviewer", "researcher"],
  "skills": ["go-conventions"],
  "urgency": "urgent"
}
```

At least one catalog list is required. Omitted lists preserve their current
selection; supplied lists replace the file-based selection; `[]` clears it.
Names must be unique and resolve through the fixed discovery directories. Null
lists, unknown arguments, malformed definitions, and missing references fail.
Both supplied catalogs form one atomic configuration update.

Compiled subagent references are preserved, and selecting a conflicting file name
is an error. `Agent.CatalogKey` identifies catalog-managed recipes; its
empty default identifies host-owned definitions. The harness assigns a content
identity from effective file settings, including prompts and tool selections.
Host code replacing a file recipe with a compiled one should leave this field empty.

The invoking agent's model, prompt, output schema, ordinary tools, callbacks, and
limits stay unchanged. Newly loaded child recipes use the current file baseline
and their own overrides. Existing child instances keep their configuration and
history. Skill instructions remain file-based and load on demand; an updated
skill notice reflects metadata changes, not a comparison of instruction bodies.

A skill-only refresh does not inspect agent definitions. A subagent-only refresh
loads skill metadata only if the selected definition graph references skills.
Discovery uses the session-owned filesystem and its path containment rules.

## Application and feedback

The tool acknowledges admission:

```json
{"status":"queued","urgency":"urgent"}
```

`urgent` applies after the complete current tool batch, before the next model
request. `normal`, the default, waits until the agent attempts task completion.
Applying the update continues that task so the agent can use the new catalog.
Urgency never interrupts a model request or already-running tools or agents.

After successful application, the next model request receives a temporary notice:

```xml
<catalog-update>
<subagent action="added">reviewer</subagent>
<skill action="removed">old-guidelines</skill>
<skill action="updated">go-conventions</skill>
</catalog-update>
```

The SDK computes differences against the catalog at application time and escapes
names as XML text. An unchanged refresh reports no catalog changes. Notices are
consumed when the model request is dispatched; they do not enter conversation
history or the archived transcript. Preflight failures do not consume them.

Discovery and admission errors return ordinary tool-error feedback. If an admitted
update is later rejected, for example due to a conflicting configuration queued
earlier, the tool opts into a one-request `<configuration-update-error>` notice.
The previous configuration stays active and no success notice is generated.

See [runtime operations](/docs/sdk/configuration/) for SDK configuration urgency
and operation-handle semantics.

