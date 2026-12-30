package banner

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"
)

func sceneVolume(t *testing.T, scene *sandScene) float64 {
	t.Helper()
	volume := sandVolume(t, scene.field)
	for _, grain := range scene.grains {
		if grain.volume < 0 || math.IsNaN(grain.volume) || math.IsInf(grain.z, 0) || math.IsNaN(grain.z) {
			t.Fatal("invalid airborne sand")
		}
		volume += grain.volume
	}
	return volume
}

func requireSceneVolume(t *testing.T, scene *sandScene, want float64) {
	t.Helper()
	if got := sceneVolume(t, scene); math.Abs(got-want) > 1e-9*math.Max(1, want) {
		t.Fatalf("bed plus airborne volume changed: %.15g -> %.15g", want, got)
	}
}

func TestSandSeedAndRendering(t *testing.T) {
	size := bannerSize{20, 7, .5}
	a, b, c := newSandScene(size, 1), newSandScene(size, 1), newSandScene(size, 2)
	initial := renderBannerFrame(a, true)
	if renderBannerFrame(a, true) != initial {
		t.Fatal("resting texture flickered")
	}
	for a.frame < bannerFrames {
		renderBannerFrame(a, true)
		renderBannerFrame(a, false)
		if err := a.advance(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := b.advance(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(a.field.heights, b.field.heights) || a.grains != b.grains {
		t.Fatal("rendering consumed physics randomness or same seed was not reproducible")
	}
	advanceSand(t, c, bannerFrames)
	if slices.Equal(a.field.heights, c.field.heights) {
		t.Fatal("different seeds did not vary the terrain")
	}
	if renderBannerFrame(a, true) != renderBannerFrame(b, true) {
		t.Fatal("same seed did not reproduce rendering")
	}
}

func TestSandGrainTexture(t *testing.T) {
	scene := newSandScene(bannerSize{80, 19, .5}, 1)
	rows := parseBannerFrame(t, renderBannerFrame(scene, true))
	count := 0
	for row, cells := range rows {
		for column, cell := range cells {
			if strings.ContainsRune(".,:`'", cell.glyph) {
				count++
				if cell.foreground < 220 || cell.foreground > 252 || cell.background < 220 || cell.background > 252 {
					t.Fatal("grain texture is too dark")
				}
				samples := sampleSand(scene.field, row, column, (bannerVector{-.6, -.8, 1}).unit())
				lo, hi := samples[0], samples[0]
				for _, v := range samples {
					lo = math.Min(lo, v)
					hi = math.Max(hi, v)
				}
				if hi-lo > 3 {
					t.Fatal("ASCII grain replaced a high-contrast surface edge")
				}
			}
		}
	}
	if count == 0 || count > 80*19/4 {
		t.Fatalf("grain texture is missing or excessive: %d", count)
	}
	for y := 0; y < scene.field.height; y++ {
		for x := 0; x < scene.field.width; x++ {
			scene.field.heights[y*scene.field.width+x] = 3 + .15*math.Sin(float64(x)*math.Pi/2) + .1*math.Cos(float64(y)*math.Pi/2)
		}
	}
	contrasted := 0
	rows = parseBannerFrame(t, renderBannerFrame(scene, true))
	for row, cells := range rows {
		for column, cell := range cells {
			samples := sampleSand(scene.field, row, column, (bannerVector{-.6, -.8, 1}).unit())
			lo, hi := samples[0], samples[0]
			for _, v := range samples {
				lo, hi = math.Min(lo, v), math.Max(hi, v)
			}
			if hi-lo > 3 {
				contrasted++
				if strings.ContainsRune(".,:`'", cell.glyph) {
					t.Fatal("ASCII texture erased actual high-contrast relief")
				}
			}
		}
	}
	if contrasted == 0 {
		t.Fatal("nonuniform fixture did not exercise the texture contrast gate")
	}
}

func TestSandCircleImperfections(t *testing.T) {
	scene := newSandScene(bannerSize{80, 19, .5}, 1)
	maxDeviation := 0.0
	for ringIndex, ring := range scene.rings {
		nominal := 1.35 + float64(ringIndex)*2.7
		previous := 0.0
		for i, pose := range ring {
			deviation := math.Hypot(pose.tool.x, pose.tool.y) - nominal
			maxDeviation = math.Max(maxDeviation, math.Abs(deviation))
			if math.Abs(deviation) > .120000001 {
				t.Fatal("circle wobble is not subtle")
			}
			if i > 0 && !pose.lift && math.Abs(deviation-previous) > .04 {
				t.Fatal("circle path jitters between adjacent samples")
			}
			previous = deviation
		}
	}
	if maxDeviation < .001 {
		t.Fatal("all circles remain mathematically perfect")
	}
}

func TestSandRectangularRake(t *testing.T) {
	field := newSandField(bannerSize{30, 9, .5}, 1)
	blade := sandTool{x: 0, y: 0, z: 2.4, halfX: .3, halfY: 1.5, roughness: .01}
	before := sandVolume(t, field)
	field.displace(blade, 0)
	requireSandVolume(t, field, before)
	for _, p := range [][2]float64{{0, 0}, {.2, 1.2}, {-.2, -1.2}} {
		h := field.heights[testSandIndex(field, p[0], p[1])]
		if h < 2.39 || h > 2.41000001 {
			t.Fatalf("blade did not make a level off-center contact at%v: %v", p, h)
		}
	}
	bank := false
	for y := 0; y < field.height; y++ {
		for x := 0; x < field.width; x++ {
			px, py := testSandPosition(field, x, y)
			h := field.heights[y*field.width+x]
			if math.Abs(px) < blade.halfX && math.Abs(py) < blade.halfY && h > 2.41000001 {
				t.Fatal("sand remains inside rectangle")
			}
			if math.Abs(px) > blade.halfX || math.Abs(py) > blade.halfY {
				bank = bank || h > 3
			}
		}
	}
	if !bank {
		t.Fatal("rectangle discarded displaced sand instead of forming banks")
	}
	field.relax(sandBounds{0, 0, field.width, field.height}, []sandTool{blade})
	requireSandVolume(t, field, before)
	for _, p := range [][2]float64{{0, 0}, {.2, 1.2}, {-.2, -1.2}} {
		if field.heights[testSandIndex(field, p[0], p[1])] > 2.41000001 {
			t.Fatal("settling entered the active rectangle")
		}
	}
}

func TestSandRandomizedGravity(t *testing.T) {
	a, b := newSandField(bannerSize{20, 7, .5}, 1), newSandField(bannerSize{20, 7, .5}, 2)
	for _, field := range []*sandField{a, b} {
		field.heights[testSandIndex(field, 0, 0)] += 1
	}
	energy := func(field *sandField) float64 {
		var sum float64
		for _, h := range field.heights {
			sum += h * h
		}
		return sum
	}
	volume := sandVolume(t, a)
	beforeA, beforeB := energy(a), energy(b)
	for _, field := range []*sandField{a, b} {
		field.relax(sandBounds{0, 0, field.width, field.height}, nil)
		requireSandVolume(t, field, volume)
	}
	if energy(a) > beforeA+1e-10 || energy(b) > beforeB+1e-10 {
		t.Fatal("random settling moved sand uphill")
	}
	if slices.Equal(a.heights, b.heights) {
		t.Fatal("settling did not vary with the seed")
	}
}

func TestSandLetterImpacts(t *testing.T) {
	scene := newSandScene(bannerSize{40, 9, .5}, 1)
	total := sceneVolume(t, scene)
	advanceSand(t, scene, bannerLetterStart-1)
	title := bannerWordmark(40)
	start := (40 - len(title)) / 2
	for scene.frame < bannerFrames {
		next := scene.frame + 1
		impact := -1
		if next >= bannerLetterStart && next < bannerLetterStart+21 && (next-bannerLetterStart)%3 == 0 {
			impact = (next - bannerLetterStart) / 3
		}
		beforeHeight := 0.0
		if impact >= 0 {
			x := (float64(start+impact*4) + .5 - 20) * .5
			beforeHeight = scene.field.heights[testSandIndex(scene.field, x, 0)]
		}
		if err := scene.advance(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireSceneVolume(t, scene, total)
		rows := parseBannerFrame(t, renderBannerFrame(scene, true))
		visible := min(7, (scene.frame-bannerLetterStart)/3+1)
		for i, want := range bannerTitle {
			cell := rows[4][start+i*4]
			if i < visible {
				if cell.glyph != want || cell.foreground != 0 {
					t.Fatalf("letter%d did not pop fully black or was hidden by sand", i)
				}
			} else if strings.ContainsRune(bannerTitle, cell.glyph) {
				t.Fatal("future letter appeared early")
			}
		}
		if impact >= 0 {
			x := (float64(start+impact*4) + .5 - 20) * .5
			if scene.field.heights[testSandIndex(scene.field, x, 0)] >= beforeHeight-.01 {
				t.Fatal("letter impact did not displace real sand")
			}
			active := 0
			for _, g := range scene.grains {
				if g.volume > 0 {
					active++
				}
			}
			if active == 0 {
				t.Fatal("impact did not launch visible airborne grains")
			}
			if impact == 0 && active != 4 {
				t.Fatalf("first letter launched %d grains, want four", active)
			}
			if sandVolume(t, scene.field) >= total {
				t.Fatal("airborne grains duplicated sand volume")
			}
		}
	}
	for _, grain := range scene.grains {
		if grain.volume != 0 {
			t.Fatal("airborne sand was not deposited before playback finished")
		}
	}
	requireSandVolume(t, scene.field, total)
}

func TestSandGrainFlight(t *testing.T) {
	scene := newSandScene(bannerSize{20, 7, .5}, 1)
	scene.frame = bannerRakeFrames + bannerSweepFrames
	volume := .001
	total := sceneVolume(t, scene)
	scene.field.heights[testSandIndex(scene.field, 0, 0)] -= volume / (scene.field.dx * scene.field.dy)
	scene.grains[0] = sandGrain{x: 0, y: 0, z: 3.2, vx: 1, vy: .5, vz: 6, volume: volume, glyph: '.'}
	requireSceneVolume(t, scene, total)
	if err := scene.advance(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := scene.grains[0]
	if first.volume == 0 || first.x <= 0 || first.y <= 0 || first.z <= 3.2 || first.vz >= 6 {
		t.Fatal("launched grain did not move outward and rise while gravity slowed it")
	}
	requireSceneVolume(t, scene, total)
	if err := scene.advance(context.Background()); err != nil {
		t.Fatal(err)
	}
	second := scene.grains[0]
	if second.volume == 0 || second.x <= first.x || second.z >= first.z || second.vz >= first.vz {
		t.Fatal("grain did not fall under gravity while continuing outward")
	}
	requireSceneVolume(t, scene, total)
	if err := scene.advance(context.Background()); err != nil {
		t.Fatal(err)
	}
	if scene.grains[0].volume != 0 {
		t.Fatal("falling grain never landed")
	}
	requireSandVolume(t, scene.field, total)
}

func TestSandAirborneRendering(t *testing.T) {
	scene := newSandScene(bannerSize{40, 9, .5}, 1)
	before := parseBannerFrame(t, renderBannerFrame(scene, true))
	column := 1
	for before[2][column].glyph == ',' {
		column++
	}
	scene.grains[0] = sandGrain{x: (float64(column) + .5 - 20) * .5, y: -1.5, z: 3.5, volume: .001, glyph: ','}
	snapshot := slices.Clone(scene.field.heights)
	after := parseBannerFrame(t, renderBannerFrame(scene, true))
	if after[2][column].glyph != ',' {
		t.Fatal("airborne grain was not projected over the terrain")
	}
	if !slices.Equal(snapshot, scene.field.heights) {
		t.Fatal("rendering airborne grains mutated their bed")
	}
}
