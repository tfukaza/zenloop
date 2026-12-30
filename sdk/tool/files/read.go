package files

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/resource"
	"github.com/tfukaza/zenloop/sdk/tool"
	"github.com/tfukaza/zenloop/sdk/workspace"
)

const defaultReadLines = 2000

const (
	ReadFileName        = "read"
	ReadFileDescription = "Read numbered UTF-8 lines from a regular file, or a bounded sorted directory listing. Supports session-relative and absolute paths, skills:// and docs:// resources. start_line is one-based and end_line is inclusive. Without end_line, return up to 2,000 lines starting at start_line (default 1). Text uses '42: content' prefixes and LF endings; omit these prefixes when editing or reusing file content. Results report the returned range, next_line (null at EOF), and truncation. Resume next_cursor with path and cursor only; the original range continues. Changed files require restarting the read. Absolute paths and parent paths are allowed."
)

type ReadFile struct{ MaxBytes int64 }

type ReadFileInput struct {
	Path   string  `json:"path" description:"Absolute or session-relative file path"`
	Cursor *string `json:"cursor,omitempty" description:"Opaque continuation; omit start_line and end_line when supplied" schema:"nullable=false"`
	Start  *int    `json:"start_line,omitempty" description:"First line, inclusive; default 1" schema:"nullable=false,minimum=1,maximum=none"`
	End    *int    `json:"end_line,omitempty" description:"Last line, inclusive; omission selects a 2,000-line page" schema:"nullable=false,minimum=1,maximum=none"`
}

// ReadFileOutput describes the returned range. Empty results have zero line
// numbers. NextLine is nil at EOF. Truncated means the default page or byte budget
// limited the response; satisfying an explicit range is not truncation. NextCursor
// continues the original range and is nil when that range or the file is complete.
type ReadFileOutput struct {
	Path       string  `json:"path"`
	Text       string  `json:"text"`
	StartLine  int     `json:"start_line"`
	EndLine    int     `json:"end_line"`
	Truncated  bool    `json:"truncated"`
	NextLine   *int    `json:"next_line"`
	NextCursor *string `json:"next_cursor"`
}

func (r ReadFile) Run(c tool.Context, args ReadFileInput) (*ReadFileOutput, error) {

	maxBytes := r.MaxBytes
	if maxBytes == 0 {
		maxBytes = workspace.DefaultMaxReadBytes
	}
	if maxBytes < 1 || maxBytes == math.MaxInt64 {
		return nil, fmt.Errorf("invalid file-read limit")
	}
	if args.Cursor != nil && (args.Start != nil || args.End != nil) {
		return nil, fmt.Errorf("cursor cannot be combined with start_line or end_line")
	}
	var resolved string
	if resource.IsURI(args.Path) {
		if c.Resources == nil {
			return nil, fmt.Errorf("resource catalog unavailable")
		}
		info, err := c.Resources.Stat(args.Path)
		if resource.IsNamespaceRoot(args.Path) || err == nil && info.IsDir() {
			return readResourceDirectory(c, args, maxBytes)
		}
		if err != nil {
			return nil, err
		}
		resolved = args.Path + resourceVersion(c)
	} else {
		if c.Files == nil {
			return nil, fmt.Errorf("read requires a session working directory")
		}
		var err error
		resolved, err = c.Files.Resolve(args.Path)
		if err != nil {
			return nil, err
		}
		if info, err := c.Files.Stat(args.Path); err == nil && info.IsDir() {
			return readResourceDirectory(c, args, maxBytes)
		}
	}

	key, err := pageQueryKey("read", struct {
		Path, Resolved, WorkingDir string
		MaxBytes                   int64
	}{args.Path, resolved, c.Files.WorkingDir() + paginationVersion(c), maxBytes})
	if err != nil {
		return nil, err
	}
	position := readPosition{Line: 1, End: args.End}
	if args.Start != nil {
		position.Line = *args.Start
	}
	if args.Cursor != nil {
		if err := decodePageCursor(*args.Cursor, "read", key, &position); err != nil {
			return nil, err
		}
	}
	if position.Line < 1 || position.Offset < 0 || position.End != nil && *position.End < position.Line {
		return nil, fmt.Errorf("invalid read range or cursor position")
	}
	start := position.Line
	end := math.MaxInt
	if start <= math.MaxInt-defaultReadLines+1 {
		end = start + defaultReadLines - 1
	}
	if position.End != nil {
		end = *position.End
	}
	if err := c.Err(); err != nil {
		return nil, err
	}
	var file fs.File
	if resource.IsURI(args.Path) {
		file, err = c.Resources.Open(args.Path)
	} else {
		file, err = c.Files.OpenRead(args.Path)
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	source := readFileSource(info)
	if args.Cursor != nil {
		if source != position.Source {
			return nil, fmt.Errorf("file changed; restart read without cursor")
		}
		if position.Offset > source.Size {
			return nil, fmt.Errorf("cursor offset exceeds file size")
		}
		var seekErr error
		if seeker, ok := file.(io.Seeker); ok {
			_, seekErr = seeker.Seek(position.Offset, io.SeekStart)
		} else {
			_, seekErr = io.CopyN(io.Discard, file, position.Offset)
		}
		if err := seekErr; err != nil {
			return nil, err
		}
	}
	offset := readOffset{Reader: file, bytes: position.Offset}
	reader := bufio.NewReader(&offset)
	if position.Offset == 0 {
		header, _ := reader.Peek(512)
		if strings.HasPrefix(http.DetectContentType(header), "image/") {
			notice := "Image file; use view_image to inspect it."
			if c.Agent == nil || !c.Agent.Parameters.Images {
				notice = "Image file; image input is disabled."
			}
			return &ReadFileOutput{Path: args.Path, Text: notice}, nil
		}

	}
	nextOffset := position.Offset
	first := 1
	if args.Cursor != nil {
		first = start
	}
	out := ReadFileOutput{Path: args.Path}
	var text strings.Builder
	var scratch []byte
	for number := first; ; number++ {
		lineOffset := offset.bytes - int64(reader.Buffered())
		selected := number >= start
		prefix := ""
		available := int64(0)
		if selected {
			prefix = strconv.Itoa(number) + ": "
			available = maxBytes - int64(text.Len()) - int64(len(prefix)) - 1
		}
		line, exists, overflow, err := readDisplayLine(c.Context, reader, scratch, available, selected)
		if err != nil {
			return nil, err
		}
		if !exists {
			break
		}
		if selected {
			if overflow {
				if out.StartLine == 0 {
					return nil, fmt.Errorf("line %d exceeds numbered read limit of %d bytes; use bash or increase the host limit", number, maxBytes)
				}
				out.Truncated = true
				next := number
				out.NextLine = &next
				nextOffset = lineOffset
				break
			}
			text.WriteString(prefix)
			text.Write(line)
			scratch = line[:0]
			text.WriteByte('\n')
			if out.StartLine == 0 {
				out.StartLine = number
			}
			out.EndLine = number
		}
		if number == end {
			if err := c.Err(); err != nil {
				return nil, err
			}
			_, err := reader.Peek(1)
			if err != nil && err != io.EOF {
				return nil, err
			}
			if err == nil {
				if number == math.MaxInt {
					return nil, fmt.Errorf("file line number exceeds supported range")
				}
				next := number + 1
				out.NextLine = &next
				out.Truncated = position.End == nil
				nextOffset = offset.bytes - int64(reader.Buffered())
			}
			break
		}
	}
	if err := c.Err(); err != nil {
		return nil, err
	}
	continues := out.NextLine != nil && (position.End == nil || *out.NextLine <= *position.End)
	if args.Cursor != nil || continues {
		after, err := file.Stat()
		if err != nil {
			return nil, err
		}
		if source != readFileSource(after) {
			return nil, fmt.Errorf("file changed while reading; restart read without cursor")
		}
	}
	if continues {
		token, err := encodePageCursor("read", key, readPosition{Offset: nextOffset, Line: *out.NextLine, End: position.End, Source: source})
		if err != nil {
			return nil, err
		}
		out.NextCursor = &token
	}
	out.Text = text.String()
	return &out, nil
}

// readDisplayLine discards skipped lines in bounded chunks. A selected line is
// retained only while it might fit; two extra bytes allow for its CRLF delimiter.
func readDisplayLine(ctx context.Context, reader *bufio.Reader, data []byte, available int64, keep bool) ([]byte, bool, bool, error) {
	data = data[:0]
	seen := false
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, false, err
		}
		fragment, err := reader.ReadSlice('\n')
		seen = seen || len(fragment) > 0
		if keep {
			if int64(len(data))+int64(len(fragment)) > max(available+2, 0) {
				return nil, true, true, nil
			}
			data = append(data, fragment...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil && err != io.EOF {
			return nil, false, false, err
		}
		if !keep || !seen {
			return nil, seen, false, nil
		}
		if len(data) > 0 && data[len(data)-1] == '\n' {
			data = data[:len(data)-1]
			if len(data) > 0 && data[len(data)-1] == '\r' {
				data = data[:len(data)-1]
			}
		}
		if int64(len(data)) > available {
			return nil, true, true, nil
		}
		if !utf8.Valid(data) {
			return nil, true, false, fmt.Errorf("line is not valid UTF-8")
		}
		return data, true, false, nil
	}
}

// readSource detects ordinary file changes; it is not a content snapshot.
type readSource struct {
	Device   uint64 `json:"device"`
	Inode    uint64 `json:"inode"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
}

func readFileSource(info os.FileInfo) readSource {
	device, inode := readFileIdentity(info)
	return readSource{device, inode, info.Size(), info.ModTime().UnixNano()}
}

type readPosition struct {
	Offset int64      `json:"offset"`
	Line   int        `json:"line"`
	End    *int       `json:"end,omitempty"`
	Source readSource `json:"source"`
}

// readOffset tracks source bytes independently of buffered read-ahead.
type readOffset struct {
	io.Reader
	bytes int64
}

func (r *readOffset) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.bytes += int64(n)
	return n, err
}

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
