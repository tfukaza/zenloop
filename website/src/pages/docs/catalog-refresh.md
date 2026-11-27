---
layout: ../../layouts/Docs.astro
title: "Catalog refresh"
---

# Catalog refresh


## Per-agent resource and configuration reloads

Each agent owns its skills and docs catalog. The fixed disk roots are
`.agents/skills/<name>/SKILL.md` and `.zenloop/docs/`, relative to the session working
directory. SDK sessions discover these roots too. Missing roots are valid.

## Go API

```go
operation, err := agent.ReloadSkills(ctx) // This agent's disk skills.
operation, err = agent.ReloadDocs(ctx)   // This agent's disk docs.
operation, err = agent.Reload(ctx)       // Its configuration and both catalogs.
if err != nil { return err }
_, err = operation.Wait(ctx)
```

Reload admission is asynchronous. The handle reports application at a safe turn
boundary; its wait context does not cancel an admitted operation. Tool batches
finish before changes publish. Invalid configuration or resource conflicts leave
the previous configuration and catalogs active.

An application can supply `Agent.Callbacks.ReloadConfig`:

```go
func(ctx context.Context, current *sdk.Agent) (sdk.AgentUpdate, error)
```

The callback receives an owned snapshot outside runtime locks and returns a patch
for that agent. Without a callback, full reload refreshes resource catalogs only.
The Code YAML adapter installs callbacks for the root and file-defined children.
Each child reloads its own source definition. Host overrides and compiled
registrations are retained. Existing relatives and running background work keep
their configuration; updated child recipes apply to future children.

Working directory, client ownership, and session resources do not change on reload.
There is no file watcher. Catalog membership changes on reload; existing disk file
contents are read at access time.

## Optional tools

SDK applications explicitly register `sdk.ReloadSkillsTool()`,
`sdk.ReloadDocsTool()`, or `sdk.ReloadTool()`. Code YAML sessions make these names
available for explicit selection:

```yaml
tools: [read, search, glob, reload_skills, reload_docs, reload]
```

Each accepts `{}` and acknowledges `{"status":"queued"}`. The tool never waits for
its own queued operation. Application failures are reported to the agent, and the
operation handle reports the error to the host.

The former selective catalog-refresh API has been replaced by these operations.
Use capability updates and policies to enable or disable individual registrations.

