package banner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	sandInteractiveEnter = "\x1b[?1049h\x1b[?25l\x1b[?1002h\x1b[?1006h\x1b[H"
	sandInteractiveLeave = "\x1b[?1002l\x1b[?1006l\x1b[0m\x1b[?25h\x1b[?1049l"
)

type sandInputEvent struct {
	kind        byte
	column, row int
}

// sandInputDecoder retains incomplete input across reads and bounds escape storage.
// Mouse reports use xterm's SGR coordinates; only the left button draws.
type sandInputDecoder struct {
	sequence [64]byte
	n        int
}

func (d *sandInputDecoder) feed(b byte) (sandInputEvent, bool) {
	if b == 'q' || b == 3 {
		d.n = 0
		return sandInputEvent{kind: 'q'}, true
	}
	if b == 27 {
		d.sequence[0] = b
		d.n = 1
		return sandInputEvent{}, false
	}
	if d.n == 0 {
		return sandInputEvent{}, false
	}
	if d.n == len(d.sequence) {
		d.n = 0
		return sandInputEvent{}, false
	}
	d.sequence[d.n] = b
	d.n++
	if d.n == 2 {
		if b != '[' && b != 'O' {
			d.n = 0
		}
		return sandInputEvent{}, false
	}
	if b < 0x40 || b > 0x7e {
		return sandInputEvent{}, false
	}
	sequence := string(d.sequence[:d.n])
	d.n = 0
	if len(sequence) == 3 && b >= 'A' && b <= 'D' {
		return sandInputEvent{kind: b}, true
	}
	if !strings.HasPrefix(sequence, "\x1b[<") || (b != 'M' && b != 'm') {
		return sandInputEvent{}, false
	}
	parts := strings.Split(sequence[3:len(sequence)-1], ";")
	if len(parts) != 3 {
		return sandInputEvent{}, false
	}
	button, errB := strconv.Atoi(parts[0])
	column, errX := strconv.Atoi(parts[1])
	row, errY := strconv.Atoi(parts[2])
	if errB != nil || errX != nil || errY != nil || button < 0 || button > 63 || button&3 != 0 || column < 1 || row < 1 {
		return sandInputEvent{}, false
	}
	kind := byte('p')
	if b == 'm' {
		kind = 'u'
	} else if button&32 != 0 {
		kind = 'd'
	}
	return sandInputEvent{kind: kind, column: column, row: row}, true
}

type sandControl struct {
	scene               *sandScene
	tool                sandTool
	touching, mouseDown bool
}

func newSandControl(scene *sandScene) *sandControl {
	return &sandControl{scene: scene, tool: sandTool{z: sandDepth, radius: sandFineRadius}}
}

func (c *sandControl) handle(ctx context.Context, event sandInputEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	size := c.scene.field.size
	next := c.tool
	switch event.kind {
	case 'u':
		c.mouseDown = false
		c.touching = false
		return nil
	case 'p', 'd':
		if event.kind == 'p' {
			c.mouseDown = true
			c.touching = false
		}
		if !c.mouseDown {
			return nil
		}
		if event.column > size.width || event.row > size.height || event.column < 1 || event.row < 1 {
			c.touching = false
			return nil
		}
		next.x = (float64(event.column) - .5 - float64(size.width)/2) * size.cellAspect
		next.y = float64(event.row) - .5 - float64(size.height)/2
	case 'A':
		next.y--
		c.mouseDown = false
	case 'B':
		next.y++
		c.mouseDown = false
	case 'C':
		next.x += size.cellAspect
		c.mouseDown = false
	case 'D':
		next.x -= size.cellAspect
		c.mouseDown = false
	default:
		return nil
	}
	halfX, halfY := float64(size.width-1)*size.cellAspect/2, float64(size.height-1)/2
	next.x = max(-halfX, min(halfX, next.x))
	next.y = max(-halfY, min(halfY, next.y))
	if c.touching {
		if err := c.scene.field.moveTool(ctx, c.tool, next); err != nil {
			return err
		}
	} else {
		c.scene.field.applyTool(next)
	}
	c.tool = next
	c.touching = true
	return nil
}

func runInteractiveSand(ctx context.Context, in io.Reader, out io.Writer) (err error) {
	input, ok := in.(*os.File)
	size, colored := bannerOutput(out)
	if !ok || !colored {
		return fmt.Errorf("interactive banner requires terminal stdin and color terminal stdout (TERM set, NO_COLOR absent)")
	}
	output := out.(*os.File)
	_, rows, _, terminal := queryBannerTerminal(output)
	if !terminal || rows < 2 {
		return fmt.Errorf("interactive banner requires at least two terminal rows")
	}
	restore, err := prepareSandInput(input)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, restore()) }()
	scene := &sandScene{field: newSandField(size, rand.Uint64())}
	return writeInteractiveSand(ctx, out, scene, func(p []byte) (int, error) { return readSandInput(input, p) })
}

// read returns (0,nil) on an idle poll, distinct from EOF or a disconnected terminal.
// This loop owns input, simulation, and output; it creates no background readers.
func writeInteractiveSand(ctx context.Context, out io.Writer, scene *sandScene, read func([]byte) (int, error)) (err error) {
	defer func() { _, cleanupErr := io.WriteString(out, sandInteractiveLeave); err = errors.Join(err, cleanupErr) }()
	if _, err := io.WriteString(out, sandInteractiveEnter); err != nil {
		return err
	}
	render := func() error {
		_, err := io.WriteString(out, "\x1b[H"+renderBannerFrame(scene, true))
		if err != nil {
			return err
		}
		const help = "Drag mouse / Arrow keys: rake sand | q or Ctrl-C: quit"
		_, err = io.WriteString(out, help[:min(len(help), scene.field.size.width)]+"\x1b[K")
		return err
	}
	if err := render(); err != nil {
		return err
	}
	control := newSandControl(scene)
	var decoder sandInputDecoder
	var input [256]byte
	lastFrame := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := read(input[:])
		for _, b := range input[:n] {
			event, ok := decoder.feed(b)
			if !ok {
				continue
			}
			if event.kind == 'q' {
				return nil
			}
			if err := control.handle(ctx, event); err != nil {
				return err
			}
		}
		if readErr != nil {
			return readErr
		}
		if time.Since(lastFrame) < 50*time.Millisecond {
			continue
		}
		var active []sandTool
		if control.touching {
			active = []sandTool{control.tool}
		}
		field := scene.field
		field.relax(sandBounds{0, 0, field.width, field.height}, active)
		if err := render(); err != nil {
			return err
		}
		lastFrame = time.Now()
	}
}
