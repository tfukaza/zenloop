package banner

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func sandVolume(t *testing.T, field *sandField) float64 {
	t.Helper()
	var volume float64
	for _, h := range field.heights {
		if math.IsNaN(h) || math.IsInf(h, 0) || h < 0 {
			t.Fatalf("invalid sand height %v", h)
		}
		volume += h * field.dx * field.dy
	}
	return volume
}

func requireSandVolume(t *testing.T, field *sandField, want float64) {
	t.Helper()
	if got := sandVolume(t, field); math.Abs(got-want) > 1e-9*math.Max(1, want) {
		t.Fatalf("sand volume changed: %.15g -> %.15g", want, got)
	}
}

func testSandPosition(field *sandField, x, y int) (float64, float64) {
	return (float64(x-field.padX)+.5)*field.dx - float64(field.size.width)*field.size.cellAspect/2,
		(float64(y-field.padY)+.5)*field.dy - float64(field.size.height)/2
}

func testSandIndex(field *sandField, x, y float64) int {
	ix := int(math.Round((x+float64(field.size.width)*field.size.cellAspect/2)/field.dx-.5)) + field.padX
	iy := int(math.Round((y+float64(field.size.height)/2)/field.dy-.5)) + field.padY
	return iy*field.width + ix
}

func TestSandSphereDisplacement(t *testing.T) {
	for _, boundary := range []bool{false, true} {
		t.Run(fmt.Sprint("boundary=", boundary), func(t *testing.T) {
			field := newSandField(bannerSize{20, 7, .5}, 1)
			if field.dx != .125 || field.dy != .25 {
				t.Fatalf("incorrect physical subpixel dimensions: %v,%v", field.dx, field.dy)
			}
			tool := sandTool{x: 0, y: 0, z: 3, radius: .45}
			if boundary {
				tool.x, tool.y = testSandPosition(field, 0, 0)
			}
			before := sandVolume(t, field)
			field.displace(tool, 0)
			requireSandVolume(t, field, before)
			dug, bank := false, false
			for y := 0; y < field.height; y++ {
				for x := 0; x < field.width; x++ {
					px, py := testSandPosition(field, x, y)
					r := math.Hypot(px-tool.x, py-tool.y)
					h := field.heights[y*field.width+x]
					if r < tool.radius {
						ceiling := tool.z - math.Sqrt(tool.radius*tool.radius-r*r)
						if h > ceiling+1e-12 {
							t.Fatal("sand remains inside sphere")
						}
						dug = dug || h < 3
					} else {
						bank = bank || h > 3
					}
				}
			}
			if !dug || !bank {
				t.Fatalf("sphere must excavate and raise outward banks: %v,%v", dug, bank)
			}
			snapshot := slices.Clone(field.heights)
			field.displace(tool, 0)
			if !slices.Equal(snapshot, field.heights) {
				t.Fatal("stationary sphere continually changes the bed without settling")
			}
			field.relax(sandBounds{0, 0, field.width, field.height}, []sandTool{tool})
			requireSandVolume(t, field, before)
			requireSphereClear(t, field, tool)
		})
	}
	field := newSandField(bannerSize{20, 7, .5}, 1)
	snapshot := slices.Clone(field.heights)
	field.displace(sandTool{z: 5, radius: .45}, 0)
	if !slices.Equal(snapshot, field.heights) {
		t.Fatal("sphere above sand changed the bed")
	}
	index := testSandIndex(field, 0, 0)
	field.heights[index] = 1
	field.displace(sandTool{z: 3, radius: .45}, 0)
	if field.heights[index] != 1 {
		t.Fatal("contact restored an existing deeper depression to a target surface")
	}
}

func requireSphereClear(t *testing.T, field *sandField, tool sandTool) {
	t.Helper()
	for y := 0; y < field.height; y++ {
		for x := 0; x < field.width; x++ {
			px, py := testSandPosition(field, x, y)
			r := math.Hypot(px-tool.x, py-tool.y)
			if r < tool.radius && field.heights[y*field.width+x] > tool.z-math.Sqrt(tool.radius*tool.radius-r*r)+1e-12 {
				t.Fatal("settling moved sand into the active sphere")
			}
		}
	}
}

func testSlopeViolation(field *sandField) float64 {
	var violation float64
	for y := 0; y < field.height; y++ {
		for x := 0; x < field.width; x++ {
			for _, d := range [][2]int{{1, 0}, {0, 1}, {1, 1}, {-1, 1}} {
				nx, ny := x+d[0], y+d[1]
				if nx < 0 || nx >= field.width || ny >= field.height {
					continue
				}
				distance := math.Hypot(float64(d[0])*field.dx, float64(d[1])*field.dy)
				excess := math.Abs(field.heights[y*field.width+x]-field.heights[ny*field.width+nx]) - math.Tan(math.Pi/6)*distance
				violation += math.Max(0, excess)
			}
		}
	}
	return violation
}

func TestSandSettling(t *testing.T) {
	field := newSandField(bannerSize{20, 7, .5}, 1)
	for y := 0; y < field.height; y++ {
		for x := 0; x < field.width; x++ {
			px, py := testSandPosition(field, x, y)
			field.heights[y*field.width+x] = 30 + .05*px + .03*py
		}
	}
	stable := slices.Clone(field.heights)
	field.relax(sandBounds{0, 0, field.width, field.height}, nil)
	if !slices.Equal(stable, field.heights) {
		t.Fatal("sub-repose slope did not remain stable")
	}
	for i := range field.heights {
		field.heights[i] = 3
	}
	field.heights[testSandIndex(field, 0, 0)] += 1
	before, violation := sandVolume(t, field), testSlopeViolation(field)
	for range 20 {
		field.relax(sandBounds{0, 0, field.width, field.height}, nil)
		requireSandVolume(t, field, before)
	}
	if testSlopeViolation(field) >= violation {
		t.Fatal("settling did not reduce steep-pile slope violations")
	}
}

func TestSandMovingSphere(t *testing.T) {
	for _, radius := range []float64{.45, 1.5} {
		field := newSandField(bannerSize{20, 7, .5}, 1)
		before := sandVolume(t, field)
		from, to := sandTool{x: -2, z: 3, radius: radius}, sandTool{x: 2, z: 3, radius: radius}
		field.displace(from, 0)
		if err := field.moveTool(context.Background(), from, to); err != nil {
			t.Fatal(err)
		}
		requireSandVolume(t, field, before)
		requireSphereClear(t, field, to)
		for _, x := range []float64{-1.5, -.5, .5, 1.5} {
			if h := field.heights[testSandIndex(field, x, 0)]; h >= 2.95 {
				t.Fatalf("radius %v left a gap in its trail at %v: %v", radius, x, h)
			}
		}
		if radius == 1.5 && field.heights[testSandIndex(field, 0, .9)] >= 3 {
			t.Fatal("larger sphere did not leave a broader trough")
		}
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		snapshot := slices.Clone(field.heights)
		if err := field.moveTool(canceled, to, from); err != context.Canceled || !slices.Equal(snapshot, field.heights) {
			t.Fatal("canceled motion mutated sand")
		}
	}
}

func TestSandFieldLighting(t *testing.T) {
	light := (bannerVector{-.6, -.8, 1}).unit()
	for _, aspect := range []float64{.5, .8} {
		field := newSandField(bannerSize{25, 7, aspect}, 1)
		for y := 0; y < field.height; y++ {
			for x := 0; x < field.width; x++ {
				px, py := testSandPosition(field, x, y)
				field.heights[y*field.width+x] = 30 + .2*px - .15*py
			}
		}
		want := (bannerVector{-.2, .15, 1}).unit()
		normal := field.normal(field.padX+10, field.padY+10)
		if math.Abs(normal.x-want.x) > 1e-11 || math.Abs(normal.y-want.y) > 1e-11 || math.Abs(normal.z-want.z) > 1e-11 {
			t.Fatalf("incorrect physical normal at aspect%v: %v, want%v", aspect, normal, want)
		}
		snapshot := slices.Clone(field.heights)
		rows := parseBannerFrame(t, renderBannerFrame(&sandScene{field: field, frame: bannerFrames}, true))
		bg := uint8(math.Round(sandShade(want, light)))
		title := bannerWordmark(field.size.width)
		start := (field.size.width - len(title)) / 2
		for i, char := range title {
			cell := rows[field.size.height/2][start+i]
			if cell.glyph != char || cell.foreground != 0 || cell.background != bg {
				t.Fatal("title did not retain the actual surface brightness")
			}
		}
		if !slices.Equal(snapshot, field.heights) {
			t.Fatal("drawing the wordmark altered the sand")
		}
		for _, gray := range sampleSand(field, 0, 0, light) {
			if math.Abs(gray-sandShade(want, light)) > 1e-9 {
				t.Fatal("sample lighting ignored field slope/aspect")
			}
		}
	}
}

func advanceSand(t *testing.T, scene *sandScene, frame int) {
	t.Helper()
	for scene.frame < frame {
		if err := scene.advance(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSandSceneSequence(t *testing.T) {
	size := bannerSize{20, 7, .5}
	scene := newSandScene(size, 1)
	before := sandVolume(t, scene.field)
	initial := slices.Clone(scene.field.heights)
	var centerBefore, sideBefore float64
	initialRows := parseBannerFrame(t, renderBannerFrame(scene, true))
	for _, row := range initialRows {
		for _, cell := range row {
			if strings.ContainsRune(bannerTitle, cell.glyph) || cell.background < 220 || cell.background > 252 {
				t.Fatal("initial bed is not flat pale sand")
			}
		}
	}
	for scene.frame < bannerFrames {
		if err := scene.advance(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireSceneVolume(t, scene, before)
		if scene.frame == 1 && slices.Equal(initial, scene.field.heights) {
			t.Fatal("first sphere contact did not move sand")
		}
		if scene.frame == bannerRakeFrames {
			centerBefore = scene.field.heights[testSandIndex(scene.field, 0, 0)]
			sideBefore = scene.field.heights[testSandIndex(scene.field, 0, .9)]
			for _, r := range []float64{1.35, 4.05} {
				if scene.field.heights[testSandIndex(scene.field, 0, -r)] >= 3 {
					t.Fatalf("circle at radius%v was not drawn", r)
				}
			}
		}
		if scene.frame == bannerRakeFrames+bannerSweepFrames {
			center := scene.field.heights[testSandIndex(scene.field, 0, 0)]
			side := scene.field.heights[testSandIndex(scene.field, 0, .9)]
			if center >= centerBefore-.1 || side >= sideBefore-.05 || math.Abs(side-center) > .12 {
				t.Fatalf("rectangular rake did not leave a mostly level strip: center %v -> %v, side %v -> %v", centerBefore, center, sideBefore, side)
			}
		}
	}
	other := newSandScene(size, 1)
	advanceSand(t, other, bannerFrames)
	if !slices.Equal(scene.field.heights, other.field.heights) {
		t.Fatal("same strokes produced different terrain")
	}
	perturbed := newSandScene(size, 1)
	perturbed.field.heights[0] += .125
	modifiedVolume := sandVolume(t, perturbed.field)
	advanceSand(t, perturbed, bannerFrames)
	requireSceneVolume(t, perturbed, modifiedVolume)
	rows := parseBannerFrame(t, renderBannerFrame(scene, true))
	for _, row := range rows {
		for _, cell := range row {
			if strings.ContainsRune(bannerTitle, cell.glyph) {
				continue
			}
			if cell.background < 220 || cell.background > 252 || (cell.glyph != ' ' && (cell.foreground < 220 || cell.foreground > 252)) {
				t.Fatal("sand is outside pale shading range")
			}
		}
	}

}

func TestSandBannerPlayback(t *testing.T) {
	size := bannerSize{20, 7, .5}
	var animated, plain bytes.Buffer
	waits := 0
	var previousDeadline time.Time
	if err := writeBanner(context.Background(), &animated, newSandScene(size, 1), true, func(_ context.Context, deadline time.Time) error {
		if waits > 0 && deadline.Sub(previousDeadline) != 50*time.Millisecond {
			t.Fatal("frame pacing accumulates computation time instead of fixed deadlines")
		}
		previousDeadline = deadline
		waits++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeBanner(context.Background(), &plain, newSandScene(size, 1), false, func(context.Context, time.Time) error { t.Fatal("static output waited"); return nil }); err != nil {
		t.Fatal(err)
	}
	frames := strings.Split(animated.String(), "\x1b[7A\r")
	if waits != bannerFrames || len(frames) != bannerFrames+1 {
		t.Fatal("animation did not advance each simulation frame")
	}
	for i, frame := range frames {
		rows := parseBannerFrame(t, frame)
		if len(rows) != 7 {
			t.Fatal("wrong frame height")
		}
		for _, row := range rows {
			if len(row) != 20 {
				t.Fatal("wrong frame width")
			}
			for _, cell := range row {
				if i < bannerLetterStart && strings.ContainsRune(bannerTitle, cell.glyph) {
					t.Fatal("wordmark appeared before the letter phase")
				}
			}
		}
	}
	scene := newSandScene(size, 1)
	advanceSand(t, scene, bannerFrames)
	if plain.String() != renderBannerFrame(scene, false) {
		t.Fatal("static output did not render the identical final simulation")
	}
	if frames[len(frames)-1] != renderBannerFrame(scene, true)+bannerReset {
		t.Fatal("animated output used a different final scene")
	}
}

func TestSandBannerDimensions(t *testing.T) {
	for _, size := range []bannerSize{{0, 0, .5}, {1, 1, .5}, {6, 2, .5}, {7, 3, .5}, {20, 4, .5}, {80, 18, .5}, {120, 19, .6}} {
		field := newSandField(size, 1)
		if size.width <= 7 {
			scene := newSandScene(size, 1)
			advanceSand(t, scene, bannerFrames)
			field = scene.field
		}
		output := renderBannerFrame(&sandScene{field: field, frame: bannerFrames}, false)
		if size.height == 0 {
			if output != "" {
				t.Fatal("empty artwork produced output")
			}
			continue
		}
		rows := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
		if len(rows) != size.height {
			t.Fatal("incorrect height")
		}
		for _, row := range rows {
			if utf8.RuneCountInString(row) != size.width {
				t.Fatal("incorrect physical terminal width")
			}
		}
		title := bannerWordmark(size.width)
		if got := strings.Index(rows[size.height/2], title); got < 0 || utf8.RuneCountInString(rows[size.height/2][:got]) != (size.width-len(title))/2 {
			t.Fatal("uncentered wordmark")
		}
	}
}

func BenchmarkSandSimulation(b *testing.B) {
	for _, width := range []int{80, 120, 160} {
		b.Run(fmt.Sprint(width), func(b *testing.B) {
			b.ReportAllocs()
			var maxFrame time.Duration
			seed := uint64(0)
			for b.Loop() {
				seed++
				scene := newSandScene(bannerSize{width, 19, .5}, seed)
				for scene.frame < bannerFrames {
					start := time.Now()
					if err := scene.advance(context.Background()); err != nil {
						b.Fatal(err)
					}
					renderBannerFrame(scene, true)
					maxFrame = max(maxFrame, time.Since(start))
				}
			}
			b.ReportMetric(float64(maxFrame.Microseconds())/1000, "max-ms/frame")
		})
	}
}

func BenchmarkSandConstruction(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		newSandScene(bannerSize{160, 19, .5}, 1)
	}
}
