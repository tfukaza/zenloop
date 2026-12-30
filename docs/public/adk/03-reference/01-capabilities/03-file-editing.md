---
slug: edit-tool
---

# File editing

The `edit` tool updates one UTF-8 file using either a string replacement or a patch. Code enables it by default. ADK hosts can register `filetools.EditFile{}` explicitly. The runtime validates the entire proposed change before writing.

## Edit arguments

| Argument or result | Behavior |
| --- | --- |
| `path` | Selects one existing regular file. |
| `old_string` / `new_string` | Replace a match. Set `replace_all` to change all non-overlapping matches. |
| `patch` | Applies one update section for the selected path, without creating or moving files. |
| `edits_applied` / `bytes_written` | Report the number of changes and the final file size. |
| `EditFile.MaxBytes` | Bounds input and output size. The default is 1 MiB. |

## Inputs and results

Each call changes one existing UTF-8 regular file using a relative or absolute path.
Choose exactly one branch:

```json
{"path":"main.go","old_string":"return oldValue","new_string":"return newValue"}
```

`new_string` may be empty. `old_string` must not be empty. Omit `replace_all` to
require a unique match, or use `true` for every non-overlapping occurrence, selected
left to right. Overlapping candidates count as ambiguity when uniqueness is required.

Alternatively:

```json
{
  "path": "main.go",
  "patch": "*** Begin Patch\n*** Update File: main.go\n@@\n-return oldValue\n+return newValue\n*** End Patch"
}
```

Patch text requires one `*** Update File: <path>` section whose path exactly
matches the argument. Multiple ordered `@@` hunks may use space-prefixed context,
`-` removals, `+` additions, an optional `@@ context` line to search after, and
`*** End of File` to anchor a hunk at EOF. Pure insertions require an anchor,
context, or an EOF marker. Empty lines in the body need a space, `-`, or `+` prefix.
Hunks operate on the original file in forward order; later hunks cannot edit
content inserted by earlier hunks. Creation, deletion, moves, multiple files,
standard unified-diff headers, and context-only/no-op patches are unsupported.

Success returns a validated object, for example:

```json
{"path":"main.go","edits_applied":1,"bytes_written":42}
```

`edits_applied` counts search replacements or changed patch hunks. `bytes_written`
is the complete updated file size, including its UTF-8 BOM. Failures remain tool
errors and can be corrected by rereading the file and providing better context.

## Matching and file guarantees

Search/replace tries literal bytes first, then a view that equates CRLF and LF,
then typographic normalization, then line-based matching that additionally ignores
trailing whitespace. Typographic normalization equates common curly quotes,
dash variants, and Unicode space variants with their ASCII counterparts. Leading
indentation remains significant for search/replace.

Patch matching tries exact line content, trailing-whitespace normalization,
indentation normalization, then typographic normalization with indentation
normalization. Each search uses the first tier with any candidates. Ambiguity at
that tier fails rather than falling back to a broader tier. Context anchors use
the same rules. No similarity scoring or arbitrary fuzzy replacement is used.

Untouched bytes and patch context lines retain their contents and endings.
Replacement lines reuse endings of retained lines, then replaced lines in place;
additional lines inherit the region's predominant ending, falling back to the
file's predominant ending and then LF. The original BOM and whether the file
ends with a newline are preserved. For a source without a final newline, trailing
newline sequences in the result are removed. Use `write` to change that state.

`MaxBytes` bounds both source and result; zero selects 1 MiB. All hunks, matching,
UTF-8, and result bounds are validated before any write. The session filesystem
opens one existing file handle, preserves permissions, rejects special files,
and resolves paths with the process's permissions, including outside the working directory. `UpdateText` serializes
with other `UpdateText` and `WriteText` operations on the same filesystem handle.
Its transform must not call another write on that handle.

This is not a transactional write: filesystem I/O errors can have partial effects,
and external writers and reads are not coordinated. Filesystem access restrictions belong to the deployment. There is no formatter, LSP, undo system,
or multi-file transaction.

## Executable definitions and per-turn rendering

Tool structs with metadata constants generate `tool.Tool.Definition()` returning `tool.Definition`. For dynamic guidance, implement `Describe(tool.DescriptionContext) (string, error)` on the same receiver as `Run`. The generator binds it as `DescriptionCallback`; registration freezes schemas without invoking the callback. See [tool generation](01-tools.md).

`Registry.Definitions()` returns owned executable definitions;
`Registry.ResolveDefinitions(ctx)` invokes callbacks in registration order and
returns owned `[]model.ToolDefinition` for model/wire consumers. Every callback
gets an independent agent snapshot. Outside an agent run, `ctx.Agent` may be nil;
custom callbacks should handle that if used in such a context.

Callbacks receive cancellation and the current agent configuration, including
`ctx.Agent.Parameters.Model`. Every model must now implement `ModelID() string`
and `Generate`; providers return their configured ID without I/O, and wrappers
forward the underlying ID. No duplicate model ID setting is added to the agent.

On every turn, after `Configure`, context preparation, and the public system
prompt/metadata callbacks, an internal metadata callback resolves tool descriptions
and renders tool/skill sections. The provider roster uses the same resolved
slice. Token counting and generation reuse that prepared request. Nil description
callbacks use static text; empty callback output replaces it; errors/cancellation
prevent generation. Callbacks run outside agent state locks; shared captures
remain application-owned and require synchronization.

The edit callback recommends `patch` when the lowercased ID contains `gpt-`,
excluding IDs containing `gpt-4` or `oss`. Other IDs get search/replace guidance.
Both formats remain accepted. This is an OpenCode-inspired heuristic, not a
measured model-quality guarantee. Update the callback on an executable definition
or wrap the typed constructor to supply different host guidance.

Sandbox code/shell descriptions resolve their nested catalogs per turn, and the
runner receives a resolved catalog from its invoking agent context before startup.
Callbacks never cross the wire or change the host-owned tool registry.

Run the offline demo with `go run ./sdk/examples/edit`.

## OpenCode credit

The edit formats, model-preference heuristic, and normalization tiers are inspired
by OpenCode. The matching and patch code adapts these pinned upstream sources:

- [Current exact-edit implementation](https://github.com/anomalyco/opencode/blob/9a611d36b971276778ae1118e72a363976a21a53/packages/core/src/tool/plugin/edit.ts)
- [Current patch parser and matching tiers](https://github.com/anomalyco/opencode/blob/9a611d36b971276778ae1118e72a363976a21a53/packages/util/src/patch.ts)
- [Earlier model-dependent tool selection](https://github.com/anomalyco/opencode/blob/3a31c4ea801915c0b050df4b3842997ea62b6e93/packages/opencode/src/tool/registry.ts)

ZenLoop uses one stable tool schema and a narrower single-file update scope.
OpenCode's MIT copyright and permission notice is included in
[`sdk/tool/files/LICENSE.opencode`](../../../../../sdk/tool/files/LICENSE.opencode).
