package banner

import (
	"context"
	"math"
	"testing"
)

func TestSandEaseOut(t *testing.T) {
	for _, sample := range [][2]float64{{-1, 0}, {0, 0}, {.25, .578125}, {.5, .875}, {.75, .984375}, {1, 1}, {2, 1}} {
		if got := sandEaseOut(sample[0]); math.Abs(got-sample[1]) > 1e-12 {
			t.Fatalf("ease-out(%v)=%v,want%v", sample[0], got, sample[1])
		}
	}
	previous, previousStep := 0.0, math.Inf(1)
	for i := 1; i <= 100; i++ {
		value := sandEaseOut(float64(i) / 100)
		step := value - previous
		if step < 0 || step > previousStep+1e-12 {
			t.Fatal("motion does not continuously slow toward its endpoint")
		}
		previous, previousStep = value, step
	}
}

func TestSandStaggeredCircleProgress(t *testing.T) {
	if circleProgress(20, 0, 0) != 0 {
		t.Fatal("empty circle schedule must not divide by zero")
	}
	if circleProgress(45, 0, 1) <= .5 || circleProgress(90, 0, 1) != 1 {
		t.Fatal("single circle is not eased over the entire drawing phase")
	}
	if circleProgress(38, 1, 2) != 0 {
		t.Fatal("second circle started before its offset")
	}
	first, second := circleProgress(39, 0, 2), circleProgress(39, 1, 2)
	if first < .95 || first >= 1 || second <= 0 || second >= first {
		t.Fatalf("circles did not overlap at the first circle's eased tail: %v,%v", first, second)
	}
	for _, count := range []int{1, 2, 9, 13} {
		for ring := range count {
			previous := 0.0
			for frame := 0; frame <= 90; frame++ {
				progress := circleProgress(frame, ring, count)
				if math.IsNaN(progress) || progress < previous || progress < 0 || progress > 1 {
					t.Fatal("invalid circle progress")
				}
				previous = progress
			}
			if previous != 1 {
				t.Fatal("drawing phase left an unfinished circle")
			}
		}
	}
}

func TestSandCircleOverlap(t *testing.T) {
	scene := newSandScene(bannerSize{40, 15, .5}, 1)
	scene.rings = scene.rings[:2]
	scene.points = make([]int, 2)
	total := sceneVolume(t, scene)
	advanceSand(t, scene, 38)
	if scene.points[0] == 0 || scene.points[0] >= len(scene.rings[0]) || scene.points[1] != 0 {
		t.Fatal("pre-overlap actual drawing does not match offsets")
	}
	if fraction := float64(scene.points[0]) / float64(len(scene.rings[0])); fraction <= .95 {
		t.Fatalf("actual circle did not ease into its final tail: fraction %v", fraction)
	}
	advanceSand(t, scene, 39)
	for i, point := range scene.points {
		if point == 0 || point >= len(scene.rings[i]) {
			t.Fatal("both circles must be partly drawn at the overlap")
		}
		requireSphereClear(t, scene.field, scene.rings[i][point-1].tool)
	}
	requireSceneVolume(t, scene, total)
	advanceSand(t, scene, bannerRakeFrames)
	for i, point := range scene.points {
		if point != len(scene.rings[i]) {
			t.Fatal("actual ring cursor did not finish")
		}
	}
	requireSceneVolume(t, scene, total)
}

func TestSandCirclesDoNotConnect(t *testing.T) {
	scene := newSandScene(bannerSize{30, 9, .5}, 1)
	scene.rings = make([][]sandPose, 2)
	for i, x := range []float64{-3, 3} {
		for point := range 20 {
			scene.rings[i] = append(scene.rings[i], sandPose{tool: sandTool{x: x, y: float64(point) * .01, z: 3, radius: .45}, lift: point == 0})
		}
	}
	scene.points = make([]int, 2)
	total := sceneVolume(t, scene)
	if err := scene.drawCircles(context.Background(), 40); err != nil {
		t.Fatal(err)
	}
	if scene.points[0] == 0 || scene.points[1] == 0 {
		t.Fatal("fixture did not exercise both paths")
	}
	if err := scene.drawCircles(context.Background(), 90); err != nil {
		t.Fatal(err)
	}
	if got := scene.field.heights[testSandIndex(scene.field, 0, 0)]; got != 3 {
		t.Fatalf("independent circles carved a connecting trail: height%v", got)
	}
	for _, x := range []float64{-3, 3} {
		if scene.field.heights[testSandIndex(scene.field, x, .1)] >= 3 {
			t.Fatal("fixture tracks were not actually drawn")
		}
	}
	requireSceneVolume(t, scene, total)
}

func TestSandSettlingWithTwoTools(t *testing.T) {
	field := newSandField(bannerSize{20, 7, .5}, 1)
	tools := []sandTool{{x: -1, z: 3, radius: .45}, {x: 1, z: 3, radius: .45}}
	total := sandVolume(t, field)
	for _, tool := range tools {
		field.displace(tool, 0)
	}
	for range 4 {
		field.relax(sandBounds{0, 0, field.width, field.height}, tools)
		requireSandVolume(t, field, total)
	}
	for _, tool := range tools {
		requireSphereClear(t, field, tool)
	}
}

func TestSandCenterEaseOut(t *testing.T) {
	scene := newSandScene(bannerSize{40, 9, .5}, 1)
	advanceSand(t, scene, bannerRakeFrames)
	extent := float64(scene.field.size.width)*scene.field.size.cellAspect/2 + 3
	advanceSand(t, scene, bannerRakeFrames+bannerSweepFrames/4)
	if scene.tool.x <= 0 {
		t.Fatal("center rake did not travel more than halfway during its first quarter")
	}
	first := scene.tool.x
	advanceSand(t, scene, bannerRakeFrames+bannerSweepFrames/2)
	second := scene.tool.x
	advanceSand(t, scene, bannerRakeFrames+3*bannerSweepFrames/4)
	third := scene.tool.x
	advanceSand(t, scene, bannerRakeFrames+bannerSweepFrames)
	if scene.tool.x != extent || !(second-first > third-second && third-second > scene.tool.x-third) {
		t.Fatal("center rake did not slow progressively to its exact endpoint")
	}
}

func TestSandCenterWobble(t *testing.T) {
	var firstPath []float64
	for _, seed := range []uint64{1, 2} {
		scene := newSandScene(bannerSize{80, 19, .5}, seed)
		advanceSand(t, scene, bannerRakeFrames)
		total := sceneVolume(t, scene)
		low, high := math.Inf(1), math.Inf(-1)
		previousX, previousY := 0.0, 0.0
		different := false
		for frame := 1; frame <= bannerSweepFrames; frame++ {
			advanceSand(t, scene, bannerRakeFrames+frame)
			x, y := scene.tool.x, scene.tool.y
			if math.Abs(y) > .240000001 || (frame > 1 && math.Abs(y-previousY) > .08*math.Abs(x-previousX)+1e-9) {
				t.Fatal("center wobble is excessive or jitters between positions")
			}
			low, high = math.Min(low, y), math.Max(high, y)
			previousX, previousY = x, y
			if seed == 1 {
				firstPath = append(firstPath, y)
			} else if math.Abs(y-firstPath[frame-1]) > 1e-6 {
				different = true
			}
			requireSceneVolume(t, scene, total)
		}
		if high-low < .18 {
			t.Fatal("center swipe still appears straight")
		}
		if seed == 2 && !different {
			t.Fatal("center wobble does not vary with the run seed")
		}
	}
}
