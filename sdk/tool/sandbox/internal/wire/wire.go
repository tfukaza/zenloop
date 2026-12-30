// Package wire defines the bounded, untrusted isolated-runner transport.
package wire

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/tfukaza/zenloop/sdk/model"
	"github.com/tfukaza/zenloop/sdk/tool/shell"
)

// ProtocolVersion is the version sent in the runner's start frame.
const ProtocolVersion = 1

const MaxFrame = 8 << 20
const MaxPayload = 1 << 20
const MaxOutput = 64 << 10

// FrameType identifies a message on the executor transport or on the tool socket
// inside the sandbox. zenloop_tools.py spells the socket request types literally.
type FrameType string

const (
	FrameStart     FrameType = "start"
	FrameExit      FrameType = "exit"
	FrameCall      FrameType = "call"
	FrameResult    FrameType = "result"
	FrameEmitImage FrameType = "emit_image"
	FrameList      FrameType = "list"
	FrameDescribe  FrameType = "describe"
)

// Mode selects the interpreter that runs a start frame's source.
type Mode string

const (
	ModePython Mode = "python"
	ModeShell  Mode = "shell"
)

// Frame is an invocation-scoped message. IDs correlate calls, never authority.
type Frame struct {
	Protocol        int                    `json:"protocol,omitempty"`
	MaxPayloadBytes int                    `json:"max_payload_bytes,omitempty"`
	Type            FrameType              `json:"type"`
	ID              uint64                 `json:"id,omitempty"`
	Name            string                 `json:"name,omitempty"`
	Arguments       json.RawMessage        `json:"arguments,omitempty"`
	Content         []model.ContentPart    `json:"content"`
	Data            json.RawMessage        `json:"data,omitempty"`
	Error           *model.ToolError       `json:"error,omitempty"`
	Mode            Mode                   `json:"mode,omitempty"`
	Source          string                 `json:"source,omitempty"`
	Catalog         []model.ToolDefinition `json:"catalog,omitempty"`
	Output          *shell.ShellOutput     `json:"output,omitempty"`
}

// Read rejects oversized frames before allocating their payload.
func Read(r io.Reader) (Frame, error) { return ReadLimit(r, MaxFrame) }

func ReadLimit(r io.Reader, limit int) (Frame, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return Frame{}, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size == 0 || uint64(size) > uint64(limit) {
		return Frame{}, fmt.Errorf("invalid sandbox frame size")
	}
	b := make([]byte, int(size))
	if _, err := io.ReadFull(r, b); err != nil {
		return Frame{}, err
	}
	var f Frame
	if err := json.Unmarshal(b, &f); err != nil {
		return Frame{}, fmt.Errorf("invalid sandbox frame")
	}
	return f, nil
}

// Writer serializes concurrent frames to one transport.
type Writer struct {
	mu    sync.Mutex
	W     io.Writer
	Limit int
}

func (w *Writer) Write(f Frame) error {
	b, err := json.Marshal(f)
	limit := w.Limit
	if limit == 0 {
		limit = MaxFrame
	}
	if err != nil || len(b) > limit {
		return fmt.Errorf("invalid sandbox frame")
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(b)))
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.W.Write(header[:]); err != nil {
		return err
	}
	_, err = w.W.Write(b)
	return err
}

func FrameLimit(payload int) int { return max(MaxFrame, payload+(64<<10)) }
