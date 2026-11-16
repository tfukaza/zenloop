package banner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestBannerColorPolicy(t *testing.T) {
	previous, existed := os.LookupEnv("NO_COLOR")
	t.Cleanup(func() {
		if existed {
			_ = os.Setenv("NO_COLOR", previous)
		} else {
			_ = os.Unsetenv("NO_COLOR")
		}
	})
	_ = os.Unsetenv("NO_COLOR")
	t.Setenv("TERM", "xterm-256color")
	file, err := os.CreateTemp(t.TempDir(), "banner")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	for _, out := range []io.Writer{new(bytes.Buffer), file} {
		if size, colored := bannerOutput(out); colored || size != (bannerSize{80, 19, 0.5}) {
			t.Fatalf("redirected output did not use the uncolored fallback: %v, %v", size, colored)
		}
	}
	device, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = device.Close() })
	if size, colored := bannerOutput(device); colored || size != (bannerSize{80, 19, 0.5}) {
		t.Fatalf("nonterminal device did not use the uncolored fallback: %v, %v", size, colored)
	}
	for _, term := range []string{"", "dumb"} {
		t.Setenv("TERM", term)
		if _, colored := bannerOutput(device); colored {
			t.Fatalf("TERM=%q enabled color", term)
		}
	}
	t.Setenv("TERM", "xterm-256color")
	for _, value := range []string{"", "1"} {
		t.Setenv("NO_COLOR", value)
		if _, colored := bannerOutput(device); colored {
			t.Fatalf("NO_COLOR=%q enabled color", value)
		}
	}
}

func parseBannerFrame(t *testing.T, text string) [][]bannerCell {
	t.Helper()
	var rows [][]bannerCell
	var row []bannerCell
	var fg, bg uint8
	for len(text) > 0 {
		switch text[0] {
		case '\x1b':
			end := strings.IndexByte(text, 'm')
			if end < 0 || !strings.HasPrefix(string(text), "\x1b[") {
				t.Fatal("invalid color sequence")
			}
			parts := strings.Split(text[2:end], ";")
			if len(parts) == 1 && parts[0] == "0" {
				fg, bg = 0, 255
			} else if len(parts) == 5 && parts[1] == "2" && parts[2] == parts[3] && parts[3] == parts[4] {
				gray, err := strconv.Atoi(parts[2])
				if err != nil || gray < 0 || gray > 255 {
					t.Fatal("invalid grayscale")
				}
				if parts[0] == "38" {
					fg = uint8(gray)
				} else if parts[0] == "48" {
					bg = uint8(gray)
				} else {
					t.Fatal("unexpected color control")
				}
			} else {
				t.Fatal("unexpected color sequence")
			}
			text = text[end+1:]
		case '\r':
			text = text[1:]
		case '\n':
			rows = append(rows, row)
			row = nil
			text = text[1:]
		default:
			glyph, size := utf8.DecodeRuneInString(text)
			row = append(row, bannerCell{glyph, fg, bg})
			text = text[size:]
		}
	}
	if len(row) != 0 {
		t.Fatal("unterminated frame row")
	}
	return rows
}

// Unicode block coverage, independently expressed as top and bottom pixel pairs.
var testBlockCoverage = map[rune][2]string{
	' ': {"00", "00"}, '█': {"11", "11"}, '▀': {"11", "00"}, '▄': {"00", "11"},
	'▌': {"10", "10"}, '▐': {"01", "01"}, '▚': {"10", "01"}, '▞': {"01", "10"},
	'▘': {"10", "00"}, '▝': {"01", "00"}, '▖': {"00", "10"}, '▗': {"00", "01"},
	'▛': {"11", "10"}, '▜': {"11", "01"}, '▙': {"10", "11"}, '▟': {"01", "11"},
}

func blockGray(t *testing.T, cell bannerCell, x, y int) float64 {
	t.Helper()
	mask, ok := testBlockCoverage[cell.glyph]
	if !ok {
		t.Fatalf("unexpected block glyph %q", cell.glyph)
	}
	if mask[y/2][x/2] == '1' {
		return float64(cell.foreground)
	}
	return float64(cell.background)
}

func TestBannerCellFit(t *testing.T) {
	for _, quadrants := range [][4]float64{{0, 0, 0, 0}, {246, 246, 246, 246}, {80, 80, 220, 220}, {220, 220, 80, 80}, {80, 220, 80, 220}, {80, 220, 220, 80}, {220, 80, 80, 220}} {
		var samples [16]float64
		for y := range 4 {
			for x := range 4 {
				samples[y*4+x] = quadrants[(y/2)*2+x/2]
			}
		}
		cell := fitBannerCell(samples)
		for y := range 4 {
			for x := range 4 {
				if got := blockGray(t, cell, x, y); got != samples[y*4+x] {
					t.Fatalf("tile %v: fitted %q reconstructs %v, want %v", quadrants, cell.glyph, got, samples[y*4+x])
				}
			}
		}
	}
	var gradient [16]float64
	for y, gray := range []float64{100, 120, 200, 220} {
		for x := range 4 {
			gradient[y*4+x] = gray
		}
	}
	cell := fitBannerCell(gradient)
	var fittedError, flatError float64
	for y := range 4 {
		for x := range 4 {
			gray := gradient[y*4+x]
			delta := blockGray(t, cell, x, y) - gray
			fittedError += delta * delta
			flatError += (160 - gray) * (160 - gray)
		}
	}
	if fittedError >= flatError {
		t.Fatal("subpixel fitting did not improve on one flat cell")
	}
}

type bannerFailWriter struct {
	bytes.Buffer
	failure error
	failed  bool
}

func (w *bannerFailWriter) Write(p []byte) (int, error) {
	if !w.failed {
		w.failed = true
		n, _ := w.Buffer.Write(p[:min(100, len(p))])
		return n, w.failure
	}
	return w.Buffer.Write(p)
}

// Avoid the embedded Buffer's WriteString bypassing the injected Write failure.
func (w *bannerFailWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

func TestBannerFailureAndCancellation(t *testing.T) {
	failure := errors.New("broken output")
	for _, colored := range []bool{false, true} {
		out := &bannerFailWriter{failure: failure}
		err := writeBanner(context.Background(), out, newSandScene(bannerSize{80, 19, 0.5}, 1), colored, nil)
		if !errors.Is(err, failure) || (colored && !strings.HasSuffix(out.String(), "\x1b[0m")) {
			t.Fatalf("colored=%v: error=%v, output=%q", colored, err, out.String())
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var out bytes.Buffer
	err := writeBanner(ctx, &out, newSandScene(bannerSize{80, 19, 0.5}, 1), true, func(ctx context.Context, _ time.Time) error {
		cancel()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) || !strings.HasSuffix(out.String(), "\x1b[0m") || strings.Contains(out.String(), "\x1b[19A") {
		t.Fatalf("cancellation did not stop and reset the first frame: %v", err)
	}
	if err := waitBannerFrame(ctx, time.Now().Add(time.Second)); !errors.Is(err, context.Canceled) {
		t.Fatalf("frame wait ignored cancellation: %v", err)
	}
	out.Reset()
	if err := writeBanner(ctx, &out, newSandScene(bannerSize{80, 19, 0.5}, 1), true, nil); !errors.Is(err, context.Canceled) || out.Len() != 0 {
		t.Fatalf("already-canceled banner wrote output: %v", err)
	}
}

func TestBannerCancellationDuringRaking(t *testing.T) {
	for _, stop := range []int{bannerRakeFrames / 2, bannerRakeFrames + bannerSweepFrames/2} {
		ctx, cancel := context.WithCancel(context.Background())
		var out bytes.Buffer
		waits := 0
		err := writeBanner(ctx, &out, newSandScene(bannerSize{80, 19, 0.5}, 1), true, func(ctx context.Context, _ time.Time) error {
			waits++
			if waits == stop {
				cancel()
			}
			return ctx.Err()
		})
		cancel()
		if !errors.Is(err, context.Canceled) || waits != stop || !strings.HasSuffix(out.String(), "\x1b[0m") {
			t.Fatalf("rake cancellation at %d: waits=%d, error=%v", stop, waits, err)
		}
		if got := len(strings.Split(out.String(), "\x1b[19A\r")); got != stop {
			t.Fatalf("cancellation at %d drew another frame: got %d", stop, got)
		}
	}
}
