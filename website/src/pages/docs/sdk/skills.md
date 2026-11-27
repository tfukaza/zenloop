---
layout: ../../../layouts/Docs.astro
title: "Skills"
---

# Skills


## Example

Registers a real SKILL.md and asks the model to load and apply it. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

```go
func example(ctx context.Context) error {
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	m, err := client.SelectModel(openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}
	skillPath, err := os.Getwd()
	if err != nil {
		return err
	}
	skillPath += "/examples/docs/skills/SKILL.md"
	root := &sdk.Agent{
		Name: "reviewer",
		Parameters: agentctx.AgentParameters{
			Model: m,
		},
		Skills: []skill.Definition{
			{
				Name:        "review-checklist",
				Description: "Checklist for reviewing an API change.",
				Path:        skillPath,
			},
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	err = session.Start("Load review-checklist and use it to review adding a new public method.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)

	return nil
}
```

<details>
<summary>Complete runnable program and setup</summary>

Run from the repository root. These examples use `gpt-6.1-sol` and make real provider requests; model output can vary. The complete program adds imports, Ctrl-C handling, bounded cleanup, and command-line error reporting.

```sh
go run ./examples/docs/skills
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/skills/main.go)

```go
// Command skills demonstrates Zenloop with a real OpenAI model.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/skill"
)

func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	m, err := client.SelectModel(openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}
	skillPath, err := os.Getwd()
	if err != nil {
		return err
	}
	skillPath += "/examples/docs/skills/SKILL.md"
	root := &sdk.Agent{
		Name: "reviewer",
		Parameters: agentctx.AgentParameters{
			Model: m,
		},
		Skills: []skill.Definition{
			{
				Name:        "review-checklist",
				Description: "Checklist for reviewing an API change.",
				Path:        skillPath,
			},
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := session.Close(cleanup); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()
	err = session.Start("Load review-checklist and use it to review adding a new public method.")
	if err != nil {
		return err
	}
	result, err := session.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Println(result.Text)

	return nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

```

</details>

Author skills using disk SKILL.md files or Go instructions, embedded files, and compiled scripts. Agents access per-agent resources through skills:// and docs://; compiled script execution requires explicit tool selection.

## Detailed contract and examples

## Bundled skills and resources

Skills and docs use one interface across disk files and compiled resources.
Automatic discovery uses `.agents/skills/<name>/SKILL.md` and `.zenloop/docs/`.
All discovered skills are enabled unless an agent's capability selection or policy
restricts them. The same conventions apply to SDK and Code sessions.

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

See the provider-free [bundled example](https://github.com/tfukaza/zenloop/blob/main/examples/bundled-skills/main.go).
It runs from an unrelated working directory after its source resources are removed.

## Namespaces and tools

`skills://<name>/...` contains the permitted skill directory. `skills://` lists
available skill names. `docs://...` merges the agent's registered docs with disk
docs. Distinct duplicate skill sources and conflicting docs paths are errors.
Each agent owns its membership snapshot; disk bytes remain live. See
[reloads](/docs/harness/reload/) for membership refresh.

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


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/skill/).


## Continue reading

- [Your first SDK agent](/docs/sdk/first-agent/)
- [Define and add tools](/docs/sdk/tool-assistant/)
- [Build a team of agents](/docs/sdk/agent-team/)
- [Sessions, agents, definitions, and tasks](/docs/sdk/runtime/)
- [Lifecycle, scheduling, and cancellation](/docs/sdk/lifecycle/)
- [Models and provider adapters](/docs/sdk/models/)
- [Messages, history, and transcripts](/docs/sdk/history/)
- [Tools and execution](/docs/sdk/tools/)
- [Tool authoring and generation](/docs/sdk/tool-generation/)
- [Subagents and retained work](/docs/sdk/subagents/)
- [Background work](/docs/sdk/background/)
- [Callbacks and events](/docs/sdk/callbacks/)
- [Runtime configuration and capability policy](/docs/sdk/configuration/)
- [Context management and compaction](/docs/sdk/context/)
- [Structured results](/docs/sdk/results/)
- [Workspaces, identities, and credentials](/docs/sdk/resources/)
- [Messaging interfaces and delivery](/docs/sdk/messaging/)
- [SDK package and API index](/docs/sdk/api/)
- [Native decision models](/docs/decisions/)
- [Image input](/docs/images/)

