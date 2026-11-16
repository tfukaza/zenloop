package builtin

import (
	"io"
	"os"
)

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
