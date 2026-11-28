package banner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"strings"
	"time"
)

const (
	bannerTitle       = "Z   E   N   L   O   O   P"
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
	title := strings.Join(strings.Split("ZENLOOP", ""), strings.Repeat(" ", spacing))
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
