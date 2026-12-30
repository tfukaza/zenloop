package banner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	bannerTitle       = "ZenLoop"
	bannerRakeFrames  = 90
	bannerSweepFrames = 20
	bannerLetterStart = bannerRakeFrames + bannerSweepFrames + 5
	bannerFrames      = bannerRakeFrames + bannerSweepFrames + 4 + 21 + 2
	bannerReset       = "\x1b[0m"
)

type bannerSize struct {
	width, height int
	cellAspect    float64
}

func bannerOutput(out io.Writer) (bannerSize, bool) {
	size := bannerSize{80, 19, 0.5}
	file, ok := out.(*os.File)
	if !ok {
		return size, false
	}
	width, height, aspect, terminal := queryBannerTerminal(file)
	if !terminal {
		return size, false
	}
	size = bannerSize{width, max(1, min(19, height-1)), aspect}
	_, noColor := os.LookupEnv("NO_COLOR")
	term := os.Getenv("TERM")
	return size, !noColor && term != "" && term != "dumb"
}

func bannerWordmark(width int) string {
	spacing := max(0, min(3, (width-7)/6))
	title := strings.Join(strings.Split(bannerTitle, ""), strings.Repeat(" ", spacing))
	return title[:min(width, len(title))]
}

func renderBannerFrame(scene *sandScene, colored bool) string {
	field := scene.field
	size := field.size
	var out strings.Builder
	out.Grow(size.width * size.height * 8)
	var foreground, background [256]string
	if colored {
		out.WriteByte('\r')
	}
	light := (bannerVector{-0.6, -0.8, 1}).unit()
	title := bannerWordmark(size.width)
	titleStart := (size.width - len(title)) / 2
	visibleTitle := scene.visibleTitle()
	for row := range size.height {
		lastForeground, lastBackground := -1, -1
		for column := range size.width {
			samples := sampleSand(field, row, column, light)
			var mean float64
			lo, hi := samples[0], samples[0]
			for _, gray := range samples {
				mean += gray / 16
				lo, hi = math.Min(lo, gray), math.Max(hi, gray)
			}
			cell := bannerCell{glyph: ' '}
			if colored {
				cell = fitBannerCell(samples)
				if cell.foreground == 246 && cell.background == 246 {
					cell.glyph = ' '
				}
			} else {
				if mean != 246 {
					cell.glyph = [...]rune{'█', '▓', '▒', '░'}[min(3, max(0, int((mean-220)/8)))]
				}
			}

			if hi-lo <= 3 && sandNoise(field.seed^0x123, column, row) < .08 {
				marks := sandGrainGlyphs
				glyph := rune(marks[int(sandNoise(field.seed^0x456, column, row)*5)])
				cell = bannerCell{glyph, uint8(math.Max(220, math.Round(mean)-10)), uint8(math.Round(mean))}
			}
			if glyph, ok := scene.airborneAt(row, column); ok {
				cell = bannerCell{glyph, uint8(math.Max(220, math.Round(mean)-12)), uint8(math.Round(mean))}
			}
			if row == size.height/2 && column >= titleStart && column < titleStart+len(visibleTitle) {
				cell = bannerCell{rune(title[column-titleStart]), 0, uint8(math.Round(mean))}
			}
			if colored {
				fg, bg := int(cell.foreground), int(cell.background)
				if bg != lastBackground {
					if background[bg] == "" {
						background[bg] = fmt.Sprintf("\x1b[48;2;%d;%d;%dm", bg, bg, bg)
					}
					out.WriteString(background[bg])
					lastBackground = bg
				}
				if fg != lastForeground {
					if foreground[fg] == "" {
						foreground[fg] = fmt.Sprintf("\x1b[38;2;%d;%d;%dm", fg, fg, fg)
					}
					out.WriteString(foreground[fg])
					lastForeground = fg
				}
			}
			out.WriteRune(cell.glyph)
		}
		if colored {
			out.WriteString(bannerReset + "\r")
		}
		out.WriteByte('\n')
	}
	return out.String()
}

func writeBanner(ctx context.Context, out io.Writer, scene *sandScene, colored bool, wait func(context.Context, time.Time) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !colored {
		for scene.frame < bannerFrames {
			if err := scene.advance(ctx); err != nil {
				return err
			}
		}
		_, err := io.WriteString(out, renderBannerFrame(scene, false))
		return err
	}
	defer func() {
		_, resetErr := io.WriteString(out, bannerReset)
		err = errors.Join(err, resetErr)
	}()
	started := time.Now()
	for frame := 0; frame <= bannerFrames; frame++ {
		if frame > 0 {
			if err := wait(ctx, started.Add(time.Duration(frame)*50*time.Millisecond)); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := scene.advance(ctx); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(out, "\x1b[%dA\r", scene.field.size.height); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(out, renderBannerFrame(scene, true)); err != nil {
			return err
		}
	}
	return nil
}

func waitBannerFrame(ctx context.Context, deadline time.Time) error {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Run renders the standalone banner or interactive sand canvas.
func Run(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 1 {
		switch args[0] {
		case "--interactive":
			return runInteractiveSand(ctx, in, out)
		case "--help", "-h":
			_, err := fmt.Fprintln(out, "Usage: zlc banner [--interactive]\n\n--interactive  Drag the mouse or use arrow keys to rake sand; q or Ctrl-C exits.")
			return err
		}
	}
	if len(args) != 0 {
		return fmt.Errorf("usage: zlc banner [--interactive]")
	}
	size, colored := bannerOutput(out)
	return writeBanner(ctx, out, newSandScene(size, rand.Uint64()), colored, waitBannerFrame)
}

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
