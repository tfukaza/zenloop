---
layout: ../../../layouts/Docs.astro
title: "Tools and execution"
---

# Tools and execution


## Example

Lets the model invoke a typed temperature-conversion tool and use its result. The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.

```go
func example(ctx context.Context) error {
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	clients, err := model.NewClientSet(map[string]model.Client{"openai": client})
	if err != nil {
		return err
	}
	m, err := clients.Select("openai", openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}

	root := &sdk.Agent{Clients: clients,
		Name: "assistant",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Use the conversion tool for temperature calculations.",
		},
		Tools: []tool.Tool{
			ToFahrenheit{DecimalPlaces: 1},
		},
	}
	session, err := sdk.NewSession(ctx, root, sdk.SessionConfig{})
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	err = session.Start("Use to_fahrenheit to convert 22 Celsius to Fahrenheit.")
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
const (
	ToFahrenheitName        = "to_fahrenheit"
	ToFahrenheitDescription = `Convert a temperature from Celsius to Fahrenheit.
Use this when reporting a temperature in Fahrenheit.`
)

type ToFahrenheit struct {
	DecimalPlaces int
}

// TemperatureInput contains the temperature to convert.
type TemperatureInput struct {
	Celsius float64 `json:"celsius" description:"Temperature in Celsius."`
}

type TemperatureOutput struct {
	Text string `json:"text"`
}

func (t ToFahrenheit) Run(ctx tool.Context, input TemperatureInput) (TemperatureOutput, error) {
	if err := ctx.Err(); err != nil {
		return TemperatureOutput{}, err
	}
	return TemperatureOutput{Text: fmt.Sprintf("%.*f F", t.DecimalPlaces, input.Celsius*9/5+32)}, nil
}

func (t ToFahrenheit) Describe(ctx tool.DescriptionContext) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return fmt.Sprintf("Convert a temperature from Celsius to Fahrenheit.\nDecimal places: %d. Include the unit.", t.DecimalPlaces), nil
}

```

<details>
<summary>Complete runnable program and setup</summary>

Run from the repository root. These examples use `gpt-6.1-sol` and make real provider requests; model output can vary. The complete program adds imports, Ctrl-C handling, bounded cleanup, and command-line error reporting.

```sh
go run ./examples/docs/tools
```

[Example source](https://github.com/tfukaza/zenloop/blob/main/examples/docs/tools/main.go)

```go
// Command tools demonstrates Zenloop with a real OpenAI model.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/tfukaza/zenloop/sdk"
	"github.com/tfukaza/zenloop/sdk/agentctx"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/provider/openai"
	"github.com/tfukaza/zenloop/sdk/tool"
)

func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	client, err := openai.NewClient(openai.ClientConfig{})
	if err != nil {
		return err
	}
	clients, err := model.NewClientSet(map[string]model.Client{"openai": client})
	if err != nil {
		return err
	}
	m, err := clients.Select("openai", openai.ModelConfig{Model: "gpt-6.1-sol", ReasoningEffort: "high"})
	if err != nil {
		return err
	}

	root := &sdk.Agent{Clients: clients,
		Name: "assistant",
		Parameters: agentctx.AgentParameters{
			Model:        m,
			SystemPrompt: "Use the conversion tool for temperature calculations.",
		},
		Tools: []tool.Tool{
			ToFahrenheit{DecimalPlaces: 1},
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
	err = session.Start("Use to_fahrenheit to convert 22 Celsius to Fahrenheit.")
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

const (
	ToFahrenheitName        = "to_fahrenheit"
	ToFahrenheitDescription = `Convert a temperature from Celsius to Fahrenheit.
Use this when reporting a temperature in Fahrenheit.`
)

type ToFahrenheit struct {
	DecimalPlaces int
}

// TemperatureInput contains the temperature to convert.
type TemperatureInput struct {
	Celsius float64 `json:"celsius" description:"Temperature in Celsius."`
}

type TemperatureOutput struct {
	Text string `json:"text"`
}

func (t ToFahrenheit) Run(ctx tool.Context, input TemperatureInput) (TemperatureOutput, error) {
	if err := ctx.Err(); err != nil {
		return TemperatureOutput{}, err
	}
	return TemperatureOutput{Text: fmt.Sprintf("%.*f F", t.DecimalPlaces, input.Celsius*9/5+32)}, nil
}

func (t ToFahrenheit) Describe(ctx tool.DescriptionContext) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return fmt.Sprintf("Convert a temperature from Celsius to Fahrenheit.\nDecimal places: %d. Include the unit.", t.DecimalPlaces), nil
}

```

</details>

tool.Context contains cancellation, agent metadata, a call ID, filesystem access, work control, and identity allocation. The filesystem is session-owned and tools must not close it. Definition schemas are snapshotted at registration, but the implementation remains shared. Dynamic descriptions run before model requests and can fail generation. Preserve wrappers when inspecting optional implementation interfaces so policy and validation remain attached.

## Detailed contract and examples

## Default coding tools

The coding harness defaults to `read`, `write`, `edit`, `bash`, `search`, and `glob`.
An explicit YAML `tools` list or repeated CLI `--tool` flags replaces this list.
The SDK enables tools only when selected by the application.

The old `read_file`, `write_file`, and `shell` selection names are removed, without
aliases. Update YAML tool lists, YAML execution-policy keys, `--tool`, and
`--sandbox-tool` arguments. Existing Go types (`builtin.ReadFile`, `WriteFile`,
`Shell`, and `ShellOutput`) and `Executor.ShellTool()` retain their names.
`--shell-env` and Go shell environment allowlists have been removed. The runner's internal `shell` protocol mode is unchanged.

```yaml
tools: [read, write, edit, bash, search, glob]
execution:
  bash: {mode: model-choice, lifetime: session}
```

File tools and search use the session's filesystem with process permissions. No container adapter
is selected or started by these tools. Bash retains host access unless the host
explicitly configures command isolation.

## Read numbered ranges

```json
{"path":"main.go","start_line":10,"end_line":11}
```

`start_line` is one-based, defaults to 1, and must be positive. `end_line` is
inclusive and must not precede it. Omitting `end_line` requests a 2,000-line page
starting at `start_line`. Ranges stream past earlier content, so a large source
file or a large skipped line does not require a whole-file read.

```json
{"path":"main.go","text":"10: func main() {\n11: }\n","start_line":10,"end_line":11,"truncated":false,"next_line":12,"next_cursor":null}
```

Text uses original file line numbers, `N: ` prefixes, and LF endings. Blank lines
remain numbered; a terminating newline does not invent an additional empty line.
Omit these display prefixes when supplying text to `edit`. The source is unchanged.
`workspace.FS.ReadText` and skill-loading content still return unnumbered raw text.

Output line numbers describe the returned lines; both are zero for an empty file
or a range beyond EOF. `next_line` is null at EOF, otherwise it identifies the
next unread line. `next_cursor` is null when the original range is complete.
Otherwise resume with `path` and `cursor` only; supplying either range argument
alongside a cursor is an error. A completed explicit range can have a non-null
`next_line` and a null `next_cursor`. `truncated` is true when the default page or byte budget limits
the response. A fully satisfied explicit range is not truncated, even when more
lines follow it. Requesting a range that extends past EOF is successful.

Read cursors record the source byte position, line number, remaining explicit
range, and file metadata. Continuation reopens the file and seeks directly after
checking its size and modification time; Unix also checks device/inode identity.
Detected changes require restarting without a cursor. These checks are best effort,
not a filesystem snapshot. `ReadFile.MaxBytes` and the session working directory
must remain unchanged. Each default continuation returns up to 2,000 more lines.

```json
{"path":"main.go","cursor":"<next_cursor>"}
```

`ReadFile.MaxBytes` bounds numbered text, including prefixes and LF separators;
zero selects 1 MiB. UTF-8 is validated only for returned lines. Complete lines are
returned until the budget is reached. If the first selected line cannot fit,
`read` returns an error; increase the host limit or use Bash for that operation.

## Search content, matching files, and counts

```json
{"pattern":"func .*Handler","path":"src","glob":"**/*.go","mode":"content","limit":100}
```

`pattern` is a nonempty Go regular expression, matched independently against each
line. `literal:true` selects plain text and `ignore_case:true` selects
case-insensitive matching. Lookaround, backreferences, and multiline matching
are unsupported. `path` defaults to the session working directory. Search has
host access: absolute paths, parent paths, and explicit symlinks are permitted.
An optional `glob` filters names relative to the selected directory, or the
basename for an explicit file. Discovered symlinks are followed with ancestor-cycle detection; special files are skipped.

`mode` selects one result array:

- `content` (default): `matches` contains one `{path,line,text}` entry per matching
  line. Line numbers are one-based and text omits the line terminator.
- `files`: `paths` lists files whose contents contain at least one matching line.
- `count`: `counts` contains `{path,count}` for files with matches; counts measure
  matching lines rather than occurrences. Two matches on one line count as one.

```json
{"mode":"count","counts":[{"path":"src/server.go","count":3}],"truncated":false,"skipped_binary":0,"skipped_large":0,"next_cursor":null}
```

Only the active array is emitted, including `[]` for no matches. Result paths
preserve the scope style: relative scopes produce relative paths, absolute scopes
produce absolute paths. Directory traversal is sorted and depth-first. Hidden and
ignored files and `.git` metadata are included.

`Search.MaxResults` defaults to 200. Model `limit` may reduce that cap. The limit
counts returned lines in content mode and returned files in files/count modes;
it does not limit the number counted within a file. `MaxOutputBytes` defaults to
a 64 KiB serialized JSON budget and `MaxFileBytes` to 1 MiB. Zero host values
select defaults and invalid limits fail before searching. All three modes validate
the complete bounded file before publishing its results: NUL bytes or invalid
UTF-8 anywhere discard that file's results. Oversized files are skipped and mark
the result truncated. Counters distinguish binary/invalid text from large files.

Truncation also reports an omitted result due to the count or byte budget. Merely
reaching a result limit exactly at EOF does not imply truncation. Missing scopes,
malformed arguments and filesystem errors remain errors; failures after successful
files preserve earlier results and mark the output truncated. Cancellation is
checked during traversal and scanning.

`builtin.Search` and the `search` selection name replace `Grep`/`grep` completely;
update Go callers, tool lists, and script calls. No compatibility alias is provided.

## Glob file paths

```json
{"pattern":"**/*.go","path":"src","limit":100}
```

`path` is a relative or absolute directory, default `.`. Patterns use `/` separators:
`*`, `?`, and character classes match within a path segment, and a whole-segment
`**` matches zero or more directory levels. Leading `./` is accepted in scopes
and patterns. Absolute patterns override `path`; parent-relative patterns are accepted. Literal prefixes are resolved before wildcard matching; `..` after a wildcard segment is unsupported. Brace expansion is unsupported.

```json
{"paths":["src/main.go","src/server/handler.go"],"truncated":false,"next_cursor":null}
```

Search and glob return nullable `next_cursor`. Resume by repeating the same query
arguments and adding `cursor`. Cursors are bound to the tool, query, session working
directory and effective host limits. They resume after the last returned result,
skipping earlier files and subtrees in sorted directory order. Search still validates
the complete resumed file before exposing its matches. Skip counters describe files
inspected during this call, not unique totals across the paginated query.

```json
{"pattern":"TODO","path":"sdk","limit":100,"cursor":"<next_cursor>"}
```

A cursor is emitted only after another valid result is found; `truncated` alone
can instead indicate oversized files or an incomplete traversal. Cursor bytes count
against the search/glob output budget. If an entry and required continuation metadata
cannot fit an empty page, the tool returns an actionable error. Tokens are versioned,
opaque, capped at 16 KiB, and replayable while sources remain unchanged. They retain
no server-side resources. Changed search trees produce best-effort continuation.

`Glob.MaxResults` defaults to 1,000 and `MaxOutputBytes` to 64 KiB. The optional
model `limit` can reduce the host cap. Only complete paths are returned. Both
search tools reserve space for their result metadata before collecting entries.

## Search traversal and command execution

Search and glob are implemented in Go and need no Git, ripgrep, or shell process.
They visit directories in sorted depth-first order, including hidden and
Git-ignored files and `.git` metadata. Discovered file and directory symlinks are followed, including outside the working directory. Ancestor directory cycles are skipped; independent aliases remain separate result paths. Special files are skipped. Cancellation is checked during
traversal and scanning. Searches are not filesystem snapshots; concurrent changes
can yield partial results and an error.

`bash` runs `bash --noprofile --norc -c` on the host or inside the configured
isolated environment. Bash is resolved through that environment's PATH. Missing
Bash is an error; there is no POSIX-shell fallback or automatic installation.
Unsandboxed Bash inherits the process environment. Captured-output limits, process-group cleanup, and background scheduling remain in effect. Tool containers retain their own isolated environments.

`--sandbox-tool` can expose `read`, `write`, `edit`, `search`, and `glob` to scripts;
exposure remains empty by default. Exposed tools use the Zenloop process's permissions and session-relative paths, even when called by a sandboxed script. Bash cannot be exposed through the host-tool
bridge. The runner image must contain Bash when isolated commands are enabled.

`write` still creates/replaces whole UTF-8 files; [edit](https://github.com/tfukaza/zenloop/blob/main/docs/edit-tool.md) modifies
existing files using search/replace or patches and retains its OpenCode credit.
Run `go run ./examples/edit` for an offline glob → numbered read → edit → search demo.


## API reference

[Exported types, fields, functions, and methods](/docs/reference/sdk/tool/).


## Continue reading

- [Your first SDK agent](/docs/sdk/first-agent/)
- [Define and add tools](/docs/sdk/tool-assistant/)
- [Build a team of agents](/docs/sdk/agent-team/)
- [Sessions, agents, definitions, and tasks](/docs/sdk/runtime/)
- [Lifecycle, scheduling, and cancellation](/docs/sdk/lifecycle/)
- [Models and provider adapters](/docs/sdk/models/)
- [Messages, history, and transcripts](/docs/sdk/history/)
- [Tool authoring and generation](/docs/sdk/tool-generation/)
- [Skills](/docs/sdk/skills/)
- [Subagents and retained work](/docs/sdk/subagents/)
- [Background work](/docs/sdk/background/)
- [Callbacks and events](/docs/sdk/callbacks/)
- [Runtime configuration and capability policy](/docs/sdk/configuration/)
- [Context management and compaction](/docs/sdk/context/)
- [Structured results](/docs/sdk/results/)
- [Workspaces, identities, and credentials](/docs/sdk/resources/)
- [Messaging interfaces and delivery](/docs/sdk/messaging/)
- [SDK package and API index](/docs/sdk/api/)

