---
slug: coding-tools
aliases:
  - harness/tools
---

# Default coding tools

Code exposes file, search, and command tools relative to the session's working directory. The default tool set includes the six operations below. Set an explicit list in project configuration or with repeated `--tool` flags when the agent needs a narrower set. OS permissions govern host tool access.

## Tool contracts

| Tool | Main input | Result |
| --- | --- | --- |
| `read` | `path`, optional line range or cursor | Numbered text lines or a resource listing. |
| `write` | `path`, `content` | Creates or replaces a text file. |
| `edit` | `path` and replacement or patch | Updates an existing text file. |
| `search` | `pattern` and optional path, filters, or cursor | Content matches, matching paths, or counts. |
| `glob` | `pattern` and optional path or cursor | Matching paths. |
| `bash` | `command` | Command outcome and captured output. |

## Managed project files

Built-in file tools and their bridge calls use the calling agent’s assignments.
An agent can read assigned disk skills, its own definition source, and sources
of directly assigned subagents. Listings and searches exclude hidden entries.
The managed skill and agent trees are read-only. Project configuration, active
team and workflow inputs, and other host-only definition sources are reserved
for trusted loaders. File tools report unavailable paths as missing. Restart
paginated reads, globs, and searches after access changes.

The same rules apply in an offline tool container. Shell commands and other
custom code run with the deployment’s operating-system permissions.


The coding harness defaults to `read`, `write`, `edit`, `bash`, `search`, and `glob`.
An explicit YAML `tools` list or repeated CLI `--tool` flags replaces this list.
The SDK enables tools only when selected by the application.

The old `read_file`, `write_file`, and `shell` selection names are removed, without
aliases. Update YAML tool lists, YAML execution-policy keys, `--tool`, and
`--sandbox-tool` arguments. The SDK exposes `ReadFile` and `WriteFile` in `sdk/tool/files`, and
`Shell` and `ShellOutput` in `sdk/tool/shell`. Sandboxed commands use
`Executor.ShellTool()`.
`--shell-env` and Go shell environment allowlists have been removed. The runner's internal `shell` protocol mode is unchanged.

```yaml
tools: [read, write, edit, bash, search, glob]
execution:
  bash: {mode: model-choice}
```

Bash defaults to `model-choice`. Use `background: true` to start a command
and immediately get a work handle. A background call can use `lifetime: "task"`
to stop when its launching task ends, or `lifetime: "session"` to keep running
across tasks. If the call omits `lifetime`, it uses the configured default,
which is `session` unless you set `execution.bash.lifetime: task`.

```json
{"command":"go test ./...","background":true,"lifetime":"task"}
```

In `background-only` mode, omit `background` and optionally choose `lifetime`.
In `foreground-only` mode, only the command argument is exposed.

In host mode, built-in file tools use the scoped session filesystem. Bash uses
process permissions unless the host configures command isolation.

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

`filetools.Search` and the `search` selection name replace `Grep`/`grep` completely;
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
exposure remains empty by default. Exposed tools use the ZenLoop process's permissions and session-relative paths, even when called by a sandboxed script. Bash cannot be exposed through the host-tool
bridge. The runner image must contain Bash when isolated commands are enabled.

`write` still creates/replaces whole UTF-8 files; [edit](../../../adk/03-reference/01-capabilities/03-file-editing.md) modifies
existing files using search/replace or patches and retains its OpenCode credit.
Run `go run ./sdk/examples/edit` for an offline glob → numbered read → edit → search demo.

[Read the runnable Go example](../../../../../sdk/examples/background/main.go).

<!-- go:example -->

## Go package reference

[File tools](/docs/reference/sdk/tool/files/) · [Shell tool](/docs/reference/sdk/tool/shell/) · [Background controls](/docs/reference/sdk/tool/background/)
