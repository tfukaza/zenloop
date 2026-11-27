// Package builtin implements optional text-file tools using the session working directory, plus explicitly enabled host search and shell tools. File writes through the session filesystem are serialized.
package builtin

import (
	"fmt"

	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/tool"
)

const (
	WriteFileName        = "write"
	WriteFileDescription = "Create or replace a UTF-8 regular file using a path relative to the session working directory. Absolute paths and parent paths are allowed. Parent directories must exist; writes and edits through this session filesystem are serialized."
)

type WriteFile struct{}

type WriteFileInput struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
}

// WriteFileOutput reports the number of UTF-8 bytes written.
type WriteFileOutput struct {
	BytesWritten int `json:"bytes_written"`
}

func (w WriteFile) Run(ctx tool.Context, args WriteFileInput) (*WriteFileOutput, error) {

	if resource.IsURI(args.Path) {
		return nil, fmt.Errorf("resource namespaces are read-only")
	}
	if args.Content == nil {
		return nil, fmt.Errorf("content is required")
	}
	n, err := ctx.Files.WriteText(ctx, args.Path, *args.Content)
	if err != nil {
		return nil, err
	}
	return &WriteFileOutput{BytesWritten: n}, nil
}
