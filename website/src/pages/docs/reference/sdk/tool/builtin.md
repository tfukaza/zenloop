---
layout: ../../../../../layouts/Docs.astro
title: "sdk/tool/builtin API"
---

# sdk/tool/builtin API


Import `github.com/tfukaza/zenloop/sdk/tool/builtin`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/tool/builtin)

```go
package builtin // import "github.com/tfukaza/zenloop/sdk/tool/builtin"

Package builtin implements optional text-file tools using the session working
directory, plus explicitly enabled host search and shell tools. File writes
through the session filesystem are serialized.

CONSTANTS

const (
	WaitToolName        = "wait_tool"
	WaitToolDescription = "Wait for a background tool. Its output is delivered automatically in a background-result message. Canceling the wait does not cancel the tool."
)
const (
	WaitAgentName        = "wait_agent"
	WaitAgentDescription = "Wait for a directly spawned agent task. Its result is delivered automatically. Canceling the wait does not cancel the agent."
)
const (
	ListBackgroundName        = "list_background"
	ListBackgroundDescription = "List directly invoked background tools and agent tasks with their retained statuses."
)
const (
	CancelBackgroundName        = "cancel_background"
	CancelBackgroundDescription = "Request cancellation of directly invoked background work by ID."
)
const (
	EditFileName        = "edit"
	EditFileDescription = "Edit one existing UTF-8 file using a session-relative or absolute path. Supply either old_string and new_string (optionally replace_all), or patch; never mix them. Read the file first and omit read-output line-number prefixes.\nSearch/replace requires nonempty old_string. An exact match wins; otherwise matching tolerates typographic quote/dash/space variants, then trailing whitespace on lines. Multiple matches fail unless replace_all is true. Add surrounding context or reread the file after a miss.\npatch accepts exactly one *** Update File: <path> section inside *** Begin Patch and *** End Patch. The header must match path. Use @@ hunks with space-prefixed context, - removals, + additions, optional @@ context anchors and *** End of File. Hunks match forward, trying exact lines, trailing whitespace, indentation, then typographic normalization; ambiguous hunks fail. Pure additions need context or an EOF marker. Add/Delete/Move operations, other files, and standard unified-diff headers are unsupported.\nThe entire edit is validated before writing. Existing permissions, BOM, unchanged text, line endings, and final-newline state are preserved. I/O errors can have partial effects; external writers are not coordinated.\nExample patch: *** Begin Patch\n*** Update File: main.go\n@@\n-return oldValue\n+return newValue\n*** End Patch"
)
const (
	WriteFileName        = "write"
	WriteFileDescription = "Create or replace a UTF-8 regular file using a path relative to the session working directory. Absolute paths and parent paths are allowed. Parent directories must exist; writes and edits through this session filesystem are serialized."
)
const (
	GlobName        = "glob"
	GlobDescription = "Find regular files with an absolute or relative glob pattern: *, ?, character classes, and whole-segment ** for zero or more directory levels. path is an absolute or session-relative directory (default .); absolute patterns override it. Results retain absolute or session-relative paths in deterministic directory order. Hidden and ignored files and .git metadata are included. Symlinks are followed; ancestor directory cycles and special files are skipped. limit is capped by host policy; results report truncation and next_cursor. Continue with cursor and the same query arguments; pages are exact on unchanged files and best effort after changes."
)
const (
	ReadFileName        = "read"
	ReadFileDescription = "Read numbered UTF-8 lines from a regular file, or a bounded sorted directory listing. Supports session-relative and absolute paths, skills:// and docs:// resources. start_line is one-based and end_line is inclusive. Without end_line, return up to 2,000 lines starting at start_line (default 1). Text uses '42: content' prefixes and LF endings; omit these prefixes when editing or reusing file content. Results report the returned range, next_line (null at EOF), and truncation. Resume next_cursor with path and cursor only; the original range continues. Changed files require restarting the read. Absolute paths and parent paths are allowed."
)
const (
	SearchName        = "search"
	SearchDescription = "Search host text files with Go regular expressions, or literal=true. mode is content (default: matching lines), files (paths with matches), or count (matching lines per file, not occurrences). path defaults to the session working directory; absolute paths, parent paths, and explicit file symlinks are allowed. glob filters names relative to the selected directory. Hidden and ignored files and .git metadata are included. Symlinks are followed, ancestor directory cycles are skipped. Special files, binary/invalid UTF-8 and oversized files are skipped. Results use deterministic directory order. Host caps bound entries, serialized bytes and input file size. Filesystem errors preserve earlier results with truncated=true. Continue with cursor=next_cursor and the same query arguments; pages are exact on unchanged files and best effort after changes."
)
const (
	ShellName        = "bash"
	ShellDescription = "Run a command with bash --noprofile --norc -c. Returns JSON with stdout, stderr, exit_code, and truncation flags. Commands start in the session working directory, inherit process permissions and environment, and may access files outside the workspace."
)
const DefaultMaxOutputBytes = 64 << 10

FUNCTIONS

func BackgroundTools() []tool.Tool
    BackgroundTools returns a fresh set of optional background management tools.


TYPES

type CancelBackground struct{}

func (CancelBackground) ConfigureDefinition(d *tool.Definition)
    ConfigureDefinition supplies the explicit validation contract for
    CancelBackground.

func (t CancelBackground) Definition() tool.Definition

func (t CancelBackground) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error)

func (CancelBackground) RequiresForeground() bool

func (CancelBackground) Run(ctx tool.Context, v CancelBackgroundInput) (json.RawMessage, error)

type CancelBackgroundInput struct {
	ID string `json:"id"`
}

type EditFile struct{ MaxBytes int64 }

func (EditFile) ConfigureDefinition(d *tool.Definition)
    ConfigureDefinition supplies the explicit validation contract for EditFile.

func (t EditFile) Definition() tool.Definition

func (e EditFile) Describe(c tool.DescriptionContext) (string, error)
    Describe selects edit guidance for the current model.

func (t EditFile) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error)

func (e EditFile) Run(c tool.Context, raw json.RawMessage) (json.RawMessage, error)

type EditFileOutput struct {
	Path         string `json:"path"`
	EditsApplied int    `json:"edits_applied"`
	BytesWritten int    `json:"bytes_written"`
}
    EditFileOutput describes a successful file edit. EditsApplied counts search
    replacements or changed patch hunks. BytesWritten includes any UTF-8 BOM.

type Glob struct{ MaxResults, MaxOutputBytes int }

func (Glob) ConfigureDefinition(d *tool.Definition)
    ConfigureDefinition supplies the explicit validation contract for Glob.

func (t Glob) Definition() tool.Definition

func (t Glob) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error)

func (g Glob) Run(c tool.Context, args GlobInput) (*GlobOutput, error)

type GlobInput struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path"`
	Limit   *int   `json:"limit"`
	Cursor  string `json:"cursor"`
}

type GlobOutput struct {
	Paths      []string `json:"paths"`
	Truncated  bool     `json:"truncated"`
	NextCursor *string  `json:"next_cursor"`
}
    GlobOutput lists absolute or session-relative paths in sorted-directory
    traversal order. Truncated reports omitted paths or incomplete traversal.
    NextCursor resumes after the last returned path without retaining directory
    or result state.

type ListBackground struct{}

func (ListBackground) ConfigureDefinition(d *tool.Definition)
    ConfigureDefinition supplies the explicit validation contract for
    ListBackground.

func (t ListBackground) Definition() tool.Definition

func (t ListBackground) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error)

func (ListBackground) RequiresForeground() bool

func (ListBackground) Run(ctx tool.Context, empty ListBackgroundInput) (json.RawMessage, error)

type ListBackgroundInput struct{}

type ReadFile struct{ MaxBytes int64 }

func (ReadFile) ConfigureDefinition(d *tool.Definition)
    ConfigureDefinition supplies the explicit validation contract for ReadFile.

func (t ReadFile) Definition() tool.Definition

func (t ReadFile) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error)

func (r ReadFile) Run(c tool.Context, args ReadFileInput) (*ReadFileOutput, error)

type ReadFileInput struct {
	Path   string  `json:"path"`
	Cursor *string `json:"cursor"`
	Start  *int    `json:"start_line"`
	End    *int    `json:"end_line"`
}

type ReadFileOutput struct {
	Path       string  `json:"path"`
	Text       string  `json:"text"`
	StartLine  int     `json:"start_line"`
	EndLine    int     `json:"end_line"`
	Truncated  bool    `json:"truncated"`
	NextLine   *int    `json:"next_line"`
	NextCursor *string `json:"next_cursor"`
}
    ReadFileOutput describes the returned range. Empty results have zero line
    numbers. NextLine is nil at EOF. Truncated means the default page or byte
    budget limited the response; satisfying an explicit range is not truncation.
    NextCursor continues the original range and is nil when that range or the
    file is complete.

type Search struct {
	MaxResults, MaxOutputBytes int
	MaxFileBytes               int64
}

func (Search) ConfigureDefinition(d *tool.Definition)
    ConfigureDefinition supplies the explicit validation contract for Search.

func (t Search) Definition() tool.Definition

func (t Search) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error)

func (g Search) Run(c tool.Context, args SearchInput) (*SearchOutput, error)

type SearchCount struct {
	Path  string `json:"path"`
	Count int    `json:"count"`
}
    SearchCount counts matching lines in one file, independently of occurrences.

type SearchInput struct {
	Pattern    string  `json:"pattern"`
	Mode       string  `json:"mode"`
	Path       string  `json:"path"`
	Glob       *string `json:"glob"`
	Literal    bool    `json:"literal"`
	IgnoreCase bool    `json:"ignore_case"`
	Limit      *int    `json:"limit"`
	Cursor     string  `json:"cursor"`
}

type SearchMatch struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}
    SearchMatch identifies one matching source line without its line terminator.

type SearchOutput struct {
	Mode          string        `json:"mode"`
	Matches       []SearchMatch `json:"matches,omitzero"`
	Paths         []string      `json:"paths,omitzero"`
	Counts        []SearchCount `json:"counts,omitzero"`
	Truncated     bool          `json:"truncated"`
	SkippedBinary int           `json:"skipped_binary"`
	SkippedLarge  int           `json:"skipped_large"`
	NextCursor    *string       `json:"next_cursor"`
}
    SearchOutput contains only the active mode's result array. Truncated
    reports omitted entries, oversized files, or an error that left the search
    incomplete. NextCursor resumes after the last returned entry. Skip counters
    describe this call; continuation revisits the current file but skips earlier
    file contents.

type Shell struct {
	MaxOutputBytes int
}

func (Shell) ConfigureDefinition(d *tool.Definition)
    ConfigureDefinition supplies the explicit validation contract for Shell.

func (t Shell) Definition() tool.Definition

func (t Shell) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error)

func (s Shell) Run(ctx tool.Context, args ShellInput) (json.RawMessage, error)

type ShellInput struct {
	Command string `json:"command"`
}

type ShellOutput struct {
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	ExitCode        int    `json:"exit_code"`
	StdoutTruncated bool   `json:"stdout_truncated"`
	StderrTruncated bool   `json:"stderr_truncated"`
}
    ShellOutput contains captured Bash streams, exit status, and truncation
    flags.

type ViewImage struct{ MaxBytes int64 }
    ViewImage reads image content using the session's filesystem and resource
    visibility. Zero MaxBytes selects 5 MiB of original encoded image data.

func (ViewImage) Definition() tool.Definition

func (v ViewImage) Execute(c tool.Context, raw json.RawMessage) (tool.Result, error)

type WaitAgent struct{}

func (WaitAgent) ConfigureDefinition(d *tool.Definition)
    ConfigureDefinition supplies the explicit validation contract for WaitAgent.

func (t WaitAgent) Definition() tool.Definition

func (t WaitAgent) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error)

func (WaitAgent) RequiresForeground() bool

func (WaitAgent) Run(ctx tool.Context, args json.RawMessage) (json.RawMessage, error)

type WaitTool struct{}

func (WaitTool) ConfigureDefinition(d *tool.Definition)
    ConfigureDefinition supplies the explicit validation contract for WaitTool.

func (t WaitTool) Definition() tool.Definition

func (t WaitTool) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error)

func (WaitTool) RequiresForeground() bool

func (WaitTool) Run(ctx tool.Context, args json.RawMessage) (json.RawMessage, error)

type WriteFile struct{}

func (WriteFile) ConfigureDefinition(d *tool.Definition)
    ConfigureDefinition supplies the explicit validation contract for WriteFile.

func (t WriteFile) Definition() tool.Definition

func (t WriteFile) Execute(ctx tool.Context, raw json.RawMessage) (tool.Result, error)

func (w WriteFile) Run(ctx tool.Context, args WriteFileInput) (*WriteFileOutput, error)

type WriteFileInput struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
}

type WriteFileOutput struct {
	BytesWritten int `json:"bytes_written"`
}
    WriteFileOutput reports the number of UTF-8 bytes written.
```
