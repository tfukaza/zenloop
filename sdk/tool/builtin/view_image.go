package builtin

import (
	"encoding/json"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/tool"
	"io"
	"io/fs"
)

// ViewImage reads image content using the session's filesystem and resource visibility.
// Zero MaxBytes selects 5 MiB of original encoded image data.
type ViewImage struct{ MaxBytes int64 }

func (ViewImage) Definition() tool.Definition {
	return tool.Definition{Name: "view_image", Description: "View an image from a filesystem path, skills://, or docs://. Image input must be enabled. No resizing or remote URL fetching.", Parameters: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}, "required": []string{"path"}, "additionalProperties": false}, OutputSchema: map[string]any{"type": "object"}}
}
func (v ViewImage) Execute(c tool.Context, raw json.RawMessage) (tool.Result, error) {
	if c.Agent == nil || !c.Agent.Parameters.Images {
		return tool.Result{}, fmt.Errorf("image input is disabled")
	}
	var args struct {
		Path string `json:"path"`
	}
	if err := tool.DecodeArguments(raw, &args); err != nil {
		return tool.Result{}, err
	}
	limit := v.MaxBytes
	if limit == 0 {
		limit = 5 << 20
	}
	if limit < 1 || limit == int64(^uint64(0)>>1) {
		return tool.Result{}, fmt.Errorf("invalid image read limit")
	}
	var file fs.File
	var err error
	if resource.IsURI(args.Path) {
		if c.Resources == nil {
			return tool.Result{}, fmt.Errorf("resource catalog unavailable")
		}
		file, err = c.Resources.Open(args.Path)
	} else {
		if c.Files == nil {
			return tool.Result{}, fmt.Errorf("view_image requires a session working directory")
		}
		file, err = c.Files.OpenRead(args.Path)
	}
	if err != nil {
		return tool.Result{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return tool.Result{}, err
	}
	if int64(len(data)) > limit {
		return tool.Result{}, fmt.Errorf("image exceeds %d byte limit", limit)
	}
	if err := c.Err(); err != nil {
		return tool.Result{}, err
	}
	image, err := model.NewImage("", data)
	if err != nil {
		return tool.Result{}, err
	}
	meta, _ := json.Marshal(map[string]any{"path": args.Path, "mime_type": image.MIMEType(), "width": image.Width(), "height": image.Height(), "bytes": len(data)})
	return tool.Result{Data: meta, Content: []model.ContentPart{{Image: image}}}, nil
}
