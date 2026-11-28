package banner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func decodeSandInput(input string) []sandInputEvent {
	var decoder sandInputDecoder
	var events []sandInputEvent
	for i := range len(input) {
		if event, ok := decoder.feed(input[i]); ok {
			events = append(events, event)
		}
	}
	return events
}

func TestSandInteractiveInput(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  []sandInputEvent
	}{
		{"\x1b[A\x1b[B\x1bOC\x1bODq\x03", []sandInputEvent{{kind: 'A'}, {kind: 'B'}, {kind: 'C'}, {kind: 'D'}, {kind: 'q'}, {kind: 'q'}}},
		{"\x1b[<0;2;3M\x1b[<32;8;3M\x1b[<0;8;3m", []sandInputEvent{{kind: 'p', column: 2, row: 3}, {kind: 'd', column: 8, row: 3}, {kind: 'u', column: 8, row: 3}}},
		{"\x1b[<4;2;3M", []sandInputEvent{{kind: 'p', column: 2, row: 3}}},
		{"\x1b[<1;2;3M\x1b[<2;2;3M\x1b[<64;2;3M\x1b[<35;2;3M\x1b[Z\x1b[<0;0;3M\x1b[<0;999999999999999999999999;3M\x1b[<0;x;3M", nil},
		{"\x1b[" + strings.Repeat("1", 100) + "M\x1b[C", []sandInputEvent{{kind: 'C'}}},
	} {
		got := decodeSandInput(tc.input)
		if len(got) != len(tc.want) {
			t.Fatalf("%q: got %v, want %v", tc.input, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("%q: got %v, want %v", tc.input, got, tc.want)
			}
		}
	}
	if got := decodeSandInput("\x1b[<0;2;3"); len(got) != 0 {
		t.Fatalf("partial mouse emitted %v", got)
	}
}

func TestSandInteractiveDrawing(t *testing.T) {
	scene := &sandScene{field: newSandField(bannerSize{40, 11, .5}, 1)}
	control := newSandControl(scene)
	initial := sandVolume(t, scene.field)
	send := func(kind byte, col, row int) {
		t.Helper()
		if err := control.handle(context.Background(), sandInputEvent{kind: kind, column: col, row: row}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := slices.Clone(scene.field.heights)
	send('d', 5, 6)
	if !slices.Equal(snapshot, scene.field.heights) {
		t.Fatal("unpressed drag changes sand")
	}
	send('p', 5, 6)
	send('d', 30, 6)
	for col := 5; col <= 30; col++ {
		x := (float64(col) - .5 - 20) * .5
		if h := scene.field.heights[testSandIndex(scene.field, x, 0)]; h >= sandDepth-.01 {
			t.Fatalf("gap in drawn line at column %d: height %v", col, h)
		}
	}
	requireSandVolume(t, scene.field, initial)
	send('u', 30, 6)
	send('p', 30, 10)
	if h := scene.field.heights[testSandIndex(scene.field, 4.75, 2)]; h != sandDepth {
		t.Fatalf("pen-up created connecting groove: %v", h)
	}
	send('d', 30, 12)
	send('d', 10, 10)
	if h := scene.field.heights[testSandIndex(scene.field, 0, 4)]; h != sandDepth {
		t.Fatalf("outside canvas created reentry connector: %v", h)
	}
	send('u', 10, 10)
	requireSandVolume(t, scene.field, initial)
	for _, step := range []struct {
		key  byte
		x, y float64
	}{{'C', -4.75, 4}, {'B', -4.75, 5}, {'D', -5.25, 5}, {'A', -5.25, 4}} {
		send(step.key, 0, 0)
		if h := scene.field.heights[testSandIndex(scene.field, step.x, step.y)]; h >= sandDepth {
			t.Fatalf("key %c did not excavate", step.key)
		}
		if control.tool.x != step.x || control.tool.y != step.y {
			t.Fatalf("key %c moved to %v,%v", step.key, control.tool.x, control.tool.y)
		}
	}
	if math.Abs(control.tool.x-(-5.25)) > 1e-9 || math.Abs(control.tool.y-4) > 1e-9 {
		t.Fatalf("arrows returned to %v,%v", control.tool.x, control.tool.y)
	}
	for range 100 {
		send('B', 0, 0)
		send('C', 0, 0)
	}
	if control.tool.x > 9.75 || control.tool.y > 5 {
		t.Fatalf("sphere escaped canvas: %v", control.tool)
	}
	for range 100 {
		send('A', 0, 0)
		send('D', 0, 0)
	}
	if control.tool.x < -9.75 || control.tool.y < -5 {
		t.Fatalf("sphere escaped lower bounds: %v", control.tool)
	}
	requireSandVolume(t, scene.field, initial)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := control.handle(ctx, sandInputEvent{kind: 'D'}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled move: %v", err)
	}
}

func TestSandInteractiveSession(t *testing.T) {
	failure := errors.New("test IO failure")
	for _, tc := range []struct {
		name   string
		read   func([]byte) (int, error)
		cancel bool
		want   error
	}{
		{name: "quit", read: strings.NewReader("\x1b[Cq").Read},
		{name: "EOF", read: strings.NewReader("").Read, want: io.EOF},
		{name: "read error", read: func([]byte) (int, error) { return 0, failure }, want: failure},
		{name: "cancel", read: func([]byte) (int, error) { return 0, nil }, cancel: true, want: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			read := tc.read
			if tc.cancel {
				read = func([]byte) (int, error) { cancel(); return 0, nil }
			}
			var out bytes.Buffer
			err := writeInteractiveSand(ctx, &out, &sandScene{field: newSandField(bannerSize{20, 7, .5}, 1)}, read)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if !strings.HasSuffix(out.String(), sandInteractiveLeave) {
				t.Fatalf("missing cleanup: %q", out.String())
			}
		})
	}
	writer := &bannerFailWriter{failure: failure}
	err := writeInteractiveSand(context.Background(), writer, &sandScene{field: newSandField(bannerSize{20, 7, .5}, 1)}, strings.NewReader("q").Read)
	if !errors.Is(err, failure) || !strings.HasSuffix(writer.String(), sandInteractiveLeave) {
		t.Fatalf("write failure cleanup: %v, %q", err, writer.String())
	}
}

func TestSandInteractiveCoordinates(t *testing.T) {
	for _, size := range []bannerSize{{40, 11, .7}, {1, 1, .5}, {3, 2, 1}} {
		scene := &sandScene{field: newSandField(size, 1)}
		control := newSandControl(scene)
		for _, point := range [][2]int{{1, 1}, {size.width, size.height}} {
			err := control.handle(context.Background(), sandInputEvent{kind: 'p', column: point[0], row: point[1]})
			wantX := (float64(point[0]) - .5 - float64(size.width)/2) * size.cellAspect
			wantY := float64(point[1]) - .5 - float64(size.height)/2
			if err != nil || math.Abs(control.tool.x-wantX) > 1e-9 || math.Abs(control.tool.y-wantY) > 1e-9 {
				t.Fatalf("size %v point %v: tool %v err %v", size, point, control.tool, err)
			}
		}
	}
}

type sandRenderFailWriter struct {
	bytes.Buffer
	calls   int
	failure error
}

func (w *sandRenderFailWriter) Write(p []byte) (int, error) {
	w.calls++
	if w.calls == 2 {
		return 0, w.failure
	}
	return w.Buffer.Write(p)
}
func (w *sandRenderFailWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }
func TestSandInteractiveRenderFailure(t *testing.T) {
	failure := errors.New("render failure")
	out := &sandRenderFailWriter{failure: failure}
	err := writeInteractiveSand(context.Background(), out, &sandScene{field: newSandField(bannerSize{20, 7, .5}, 1)}, strings.NewReader("q").Read)
	if !errors.Is(err, failure) || !strings.HasSuffix(out.String(), sandInteractiveLeave) {
		t.Fatalf("render failure cleanup: %v, %q", err, out.String())
	}
}

func TestSandInteractiveMousePressLiftsKeyboard(t *testing.T) {
	scene := &sandScene{field: newSandField(bannerSize{40, 11, .5}, 1)}
	control := newSandControl(scene)
	if err := control.handle(context.Background(), sandInputEvent{kind: 'C'}); err != nil {
		t.Fatal(err)
	}
	if h := scene.field.heights[testSandIndex(scene.field, .5, 0)]; h >= sandDepth {
		t.Fatal("arrow did not excavate")
	}
	if err := control.handle(context.Background(), sandInputEvent{kind: 'p', column: 35, row: 6}); err != nil {
		t.Fatal(err)
	}
	if h := scene.field.heights[testSandIndex(scene.field, 4, 0)]; h != sandDepth {
		t.Fatalf("mouse press connected to keyboard groove: %v", h)
	}
}
