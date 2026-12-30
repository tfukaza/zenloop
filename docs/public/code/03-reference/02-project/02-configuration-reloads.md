---
slug: harness/reload
api: code/yaml
aliases:
  - catalog-refresh
---

# Configuration reloads

Reload skills, docs, or full configuration for the invoking agent at a safe turn boundary. Existing relatives retain their configuration, and failed reloads preserve the prior snapshot.

## Reload APIs

| API or command | Behavior |
| --- | --- |
| `ReloadSkills` / `ReloadDocs` | Refreshes one agent's assigned skill or documentation catalog. |
| `Reload` | Applies configuration changes and refreshes both resource catalogs. |
| `operation.Wait` | Waits for application at a safe runtime boundary. |
| `zlc settings inspect` | Reads project settings or the last committed settings for a hosted agent. |
| `zlc settings reload` | Queues a full reload for a loaded agent on a worker. |

Each agent owns its skills and docs catalog. The SDK uses the skill definitions
in each agent recipe. Code YAML discovers disk definitions under
`.agents/skills/<name>/SKILL.md` and assigns them through the agent's resolved
`skills:` list. Code also uses `.zenloop/docs/` as its documentation root.

## Go API

```go
operation, err := agent.ReloadSkills(ctx) // Resources of the agent's assigned skills.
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
Each child reloads its own source definition. Code rebinds the agent with the
host overrides and registered compiled skills. An SDK callback that supplies
`AgentUpdate.Skills` replaces that recipe's registrations, including compiled
ones. Existing relatives and running background work keep their configuration.
Updated child recipes apply to future children.

Working directory, client ownership, and session resources do not change on reload.
A skill-only refresh reindexes files under the assigned definitions. It keeps
the same skill names, metadata, and selections. A trusted config reload or host
update can change assignments. Existing disk file contents are read at access
time.

## Optional tools

SDK applications explicitly register `sdk.ReloadSkillsTool()`,
`sdk.ReloadDocsTool()`, or `sdk.ReloadTool()`. Code YAML sessions make these names
available for explicit selection:

```yaml
tools: [read, search, glob, reload_skills, reload_docs, reload]
```

Each accepts `{}` and acknowledges `{"status":"queued"}`. The tool never waits for
its own queued operation. On failure, the agent receives a generic notice and
the host operation handle provides the error details.

Use capability updates and policies to enable or disable individual registrations.

## Inspect and reload settings

```sh
zlc settings inspect --cwd /path/to/project
zlc settings inspect --worker "$WORKER_URL"
zlc settings inspect --worker "$WORKER_URL" --session "$SESSION_ID" --agent "$AGENT_ID"
zlc settings reload --worker "$WORKER_URL" --session "$SESSION_ID" --agent "$AGENT_ID"
```

Commands return JSON. Worker commands authenticate with `ZLC_WORKER_TOKEN`. Project inspection lists the declared models and whether credential sources are configured. Per-agent inspection reads the last committed model, image setting, and limits, including for saved or hibernated agents. Edit the project files before requesting a reload. A rejected reload keeps the prior configuration. Worker reload requires a loaded agent and rejects pinned or active run settings.

The Go client exposes `ProjectSettings`, `AgentSettings`, and `ReloadSettings`. The worker routes are `GET /api/v1/settings`, `GET /api/v1/sessions/{session}/agents/{agent}/settings`, and `POST /api/v1/sessions/{session}/agents/{agent}/reload` with an empty JSON object.
