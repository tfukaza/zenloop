package builtin

import (
	"fmt"
	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/tool"
	"strconv"
	"strings"
)

func readResourceDirectory(c tool.Context, args ReadFileInput, maxBytes int64) (*ReadFileOutput, error) {
	var paths []string
	var err error
	if resource.IsURI(args.Path) {
		paths, err = c.Resources.Paths(args.Path, true)
	} else {
		entries, e := c.Files.ReadDir(args.Path)
		err = e
		for _, entry := range entries {
			paths = append(paths, searchPath(args.Path, entry.Name()))
		}
	}
	if err != nil {
		return nil, err
	}
	prefix := args.Path
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	var children []string
	for _, p := range paths {
		tail := strings.TrimPrefix(p, prefix)
		if !strings.Contains(tail, "/") {
			children = append(children, p)
		}
	}
	key, err := pageQueryKey("directory", struct {
		Path     string
		Version  string
		MaxBytes int64
	}{args.Path, paginationVersion(c), maxBytes})
	if err != nil {
		return nil, err
	}
	pos := searchPosition{}
	if args.Cursor != nil {
		if err := decodePageCursor(*args.Cursor, "directory", key, &pos); err != nil {
			return nil, err
		}
	}
	if args.Start != nil || args.End != nil {
		return nil, fmt.Errorf("directory listings do not accept line ranges")
	}
	out := &ReadFileOutput{Path: args.Path}
	var b strings.Builder
	for i, p := range children {
		if i < pos.Line {
			continue
		}
		line := p + "\n"
		if int64(b.Len()+len(line)) > maxBytes || i-pos.Line >= 1000 {
			if b.Len() == 0 {
				return nil, fmt.Errorf("directory entry exceeds output limit")
			}
			token, err := encodePageCursor("directory", key, searchPosition{Line: i})
			if err != nil {
				return nil, err
			}
			out.NextCursor = &token
			out.Truncated = true
			break
		}
		b.WriteString(line)
	}
	out.Text = b.String()
	return out, nil
}

func resourceVersion(c tool.Context) string { return strconv.FormatUint(c.Resources.Version(), 10) }

func paginationVersion(c tool.Context) string {
	return ":" + strconv.FormatUint(c.Files.Revision(), 10) + ":" + resourceVersion(c)
}
