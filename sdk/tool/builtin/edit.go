package builtin

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

const (
	EditFileName        = "edit"
	EditFileDescription = "Edit one existing UTF-8 file using a session-relative or absolute path. Supply either old_string and new_string (optionally replace_all), or patch; never mix them. Read the file first and omit read-output line-number prefixes.\nSearch/replace requires nonempty old_string. An exact match wins; otherwise matching tolerates typographic quote/dash/space variants, then trailing whitespace on lines. Multiple matches fail unless replace_all is true. Add surrounding context or reread the file after a miss.\npatch accepts exactly one *** Update File: <path> section inside *** Begin Patch and *** End Patch. The header must match path. Use @@ hunks with space-prefixed context, - removals, + additions, optional @@ context anchors and *** End of File. Hunks match forward, trying exact lines, trailing whitespace, indentation, then typographic normalization; ambiguous hunks fail. Pure additions need context or an EOF marker. Add/Delete/Move operations, other files, and standard unified-diff headers are unsupported.\nThe entire edit is validated before writing. Existing permissions, BOM, unchanged text, line endings, and final-newline state are preserved. I/O errors can have partial effects; external writers are not coordinated.\nExample patch: *** Begin Patch\n*** Update File: main.go\n@@\n-return oldValue\n+return newValue\n*** End Patch"
)

type EditFile struct{ MaxBytes int64 }

type editArguments struct {
	Path  string  `json:"path"`
	Old   *string `json:"old_string"`
	New   *string `json:"new_string"`
	All   *bool   `json:"replace_all"`
	Patch *string `json:"patch"`
}

// EditFileOutput describes a successful file edit. EditsApplied counts search
// replacements or changed patch hunks. BytesWritten includes any UTF-8 BOM.
type EditFileOutput struct {
	Path         string `json:"path"`
	EditsApplied int    `json:"edits_applied"`
	BytesWritten int    `json:"bytes_written"`
}

func (e EditFile) Run(c tool.Context, raw json.RawMessage) (json.RawMessage, error) {
	var args editArguments
	if err := tool.DecodeArguments(raw, &args); err != nil {
		return nil, err
	}
	if resource.IsURI(args.Path) {
		return nil, fmt.Errorf("resource namespaces are read-only")
	}
	if args.Patch != nil && (args.Old != nil || args.New != nil || args.All != nil) {
		return nil, fmt.Errorf("supply either old_string/new_string or patch")
	}
	if args.Patch == nil {
		if args.Old == nil || args.New == nil {
			return nil, fmt.Errorf("old_string and new_string are required when patch is absent")
		}
		if *args.Old == "" {
			return nil, fmt.Errorf("old_string must not be empty")
		}
		if *args.Old == *args.New {
			return nil, fmt.Errorf("no changes: old_string and new_string are identical")
		}
	}
	var hunks []editHunk
	if args.Patch != nil {
		var err error
		hunks, err = parseEditPatch(args.Path, *args.Patch)
		if err != nil {
			return nil, err
		}
	}
	count := 0
	maxBytes := e.MaxBytes
	if maxBytes == 0 {
		maxBytes = workspace.DefaultMaxReadBytes
	}
	n, err := c.Files.UpdateText(c, args.Path, e.MaxBytes, func(before string) (string, error) {
		var after string
		var err error
		if args.Patch != nil {
			after, count, err = applyEditPatch(c, before, hunks, maxBytes)
		} else {
			after, count, err = replaceEditText(c, before, *args.Old, *args.New, args.All != nil && *args.All, maxBytes)
		}
		if err != nil {
			return "", err
		}
		after = preserveFinalNewline(before, after)
		if strings.HasPrefix(before, "\ufeff") && !strings.HasPrefix(after, "\ufeff") {
			after = "\ufeff" + after
		}
		if before == after {
			return "", fmt.Errorf("no changes to apply")
		}
		return after, nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(EditFileOutput{Path: args.Path, EditsApplied: count, BytesWritten: n})
}

const editDescription = `Edit one existing UTF-8 file using a session-relative or absolute path. Supply either old_string and new_string (optionally replace_all), or patch; never mix them. Read the file first and omit read-output line-number prefixes.
Search/replace requires nonempty old_string. An exact match wins; otherwise matching tolerates typographic quote/dash/space variants, then trailing whitespace on lines. Multiple matches fail unless replace_all is true. Add surrounding context or reread the file after a miss.
patch accepts exactly one *** Update File: <path> section inside *** Begin Patch and *** End Patch. The header must match path. Use @@ hunks with space-prefixed context, - removals, + additions, optional @@ context anchors and *** End of File. Hunks match forward, trying exact lines, trailing whitespace, indentation, then typographic normalization; ambiguous hunks fail. Pure additions need context or an EOF marker. Add/Delete/Move operations, other files, and standard unified-diff headers are unsupported.
The entire edit is validated before writing. Existing permissions, BOM, unchanged text, line endings, and final-newline state are preserved. I/O errors can have partial effects; external writers are not coordinated.
Example patch: *** Begin Patch
*** Update File: main.go
@@
-return oldValue
+return newValue
*** End Patch`

// Describe selects edit guidance for the current model.
func (e EditFile) Describe(c tool.DescriptionContext) (string, error) {
	id := ""
	if c.Agent != nil && c.Agent.Parameters.Model != nil {
		id = strings.ToLower(c.Agent.Parameters.Model.ModelID())
	}
	preference := "Prefer old_string/new_string search/replace for this model."
	if strings.Contains(id, "gpt-") && !strings.Contains(id, "gpt-4") && !strings.Contains(id, "oss") {
		preference = "Prefer patch for this model."
	}
	return preference + "\n" + editDescription, nil
}

func preserveFinalNewline(before, after string) string {
	if strings.HasSuffix(before, "\n") {
		if !strings.HasSuffix(after, "\n") {
			after += lineEnding(before)
		}
	} else if strings.HasSuffix(after, "\n") {
		for strings.HasSuffix(after, "\n") {
			after = strings.TrimSuffix(strings.TrimSuffix(after, "\n"), "\r")
		}
	}
	return after
}

func lineEnding(text string) string {
	crlf := strings.Count(text, "\r\n")
	if crlf > strings.Count(text, "\n")-crlf {
		return "\r\n"
	}
	return "\n"
}
