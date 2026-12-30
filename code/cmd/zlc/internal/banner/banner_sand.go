package banner

import (
	"context"
	"math"
	"math/rand/v2"
)

const (
	sandDepth      = 3.0
	sandFineRadius = .45
)

// sandTool uses a positive radius for a sphere, otherwise rectangular half-extents.
type sandTool struct{ x, y, z, radius, halfX, halfY, roughness float64 }
type sandBounds struct{ x0, y0, x1, y1 int }

// sandField owns fixed-area columns. Heights are the sole volume state;
// the padded, closed bed retains sand pushed beyond the visible banner.
type sandField struct {
	size                      bannerSize
	width, height, padX, padY int
	dx, dy                    float64
	heights                   []float64
	seed, contact             uint64
	rng                       *rand.Rand
}

func newSandField(size bannerSize, seed uint64) *sandField {
	dx, dy := size.cellAspect/4, .25
	margin := 6 + math.Max(dx, dy)
	px, py := int(math.Ceil(margin/dx)), int(math.Ceil(margin/dy))
	s := &sandField{size: size, width: size.width*4 + 2*px, height: size.height*4 + 2*py, padX: px, padY: py, dx: dx, dy: dy, seed: seed, rng: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))}
	s.heights = make([]float64, s.width*s.height)
	for i := range s.heights {
		s.heights[i] = sandDepth
	}
	return s
}

func (s *sandField) position(x, y int) (float64, float64) {
	return (float64(x-s.padX)+.5)*s.dx - float64(s.size.width)*s.size.cellAspect/2,
		(float64(y-s.padY)+.5)*s.dy - float64(s.size.height)/2
}

func (s *sandField) bounds(x, y, r float64) sandBounds {
	cx := (x+float64(s.size.width)*s.size.cellAspect/2)/s.dx + float64(s.padX)
	cy := (y+float64(s.size.height)/2)/s.dy + float64(s.padY)
	return sandBounds{
		max(0, min(s.width, int(math.Floor(cx-r/s.dx))-1)),
		max(0, min(s.height, int(math.Floor(cy-r/s.dy))-1)),
		max(0, min(s.width, int(math.Ceil(cx+r/s.dx))+1)),
		max(0, min(s.height, int(math.Ceil(cy+r/s.dy))+1)),
	}
}

func (t sandTool) ceiling(x, y float64) float64 {
	if t.radius > 0 {
		d2 := (x-t.x)*(x-t.x) + (y-t.y)*(y-t.y)
		if d2 >= t.radius*t.radius {
			return math.Inf(1)
		}
		return math.Max(0, t.z-math.Sqrt(t.radius*t.radius-d2))
	}
	if math.Abs(x-t.x) > t.halfX || math.Abs(y-t.y) > t.halfY {
		return math.Inf(1)
	}
	return math.Max(0, t.z)
}

func (t sandTool) reach() float64 {
	if t.radius > 0 {
		return 2 * t.radius
	}
	return math.Hypot(t.halfX, t.halfY) + .9
}

func (t sandTool) bankWeight(x, y float64) float64 {
	if t.radius > 0 {
		r := math.Hypot(x-t.x, y-t.y)
		if r < t.radius || r >= 2*t.radius {
			return 0
		}
		return 2*t.radius - r
	}
	dx, dy := math.Max(0, math.Abs(x-t.x)-t.halfX), math.Max(0, math.Abs(y-t.y)-t.halfY)
	distance := math.Hypot(dx, dy)
	if distance == 0 || distance >= .9 {
		return 0
	}
	weight := .9 - distance
	if x > t.x+t.halfX {
		return weight * 2
	}
	if math.Abs(y-t.y) > t.halfY {
		return weight
	}
	return weight * .25
}

func (s *sandField) ceiling(tool sandTool, x, y float64) float64 {
	cap := tool.ceiling(x, y)
	if !math.IsInf(cap, 1) && tool.roughness > 0 {
		cap += tool.roughness * (2*sandNoise(s.seed^0x42, int(math.Floor(x/s.dx)), int(math.Floor(y/s.dy))) - 1)
	}
	return math.Max(0, cap)
}

// displace conservatively moves intersecting sand into surrounding banks.
// An impact can reserve a fraction of displaced volume for airborne grains.
func (s *sandField) displace(tool sandTool, airFraction float64) float64 {
	bounds := s.bounds(tool.x, tool.y, tool.reach())
	weightAt := func(x, y int) float64 {
		px, py := s.position(x, y)
		return tool.bankWeight(px, py) * (.9 + .2*sandNoise(s.seed^(s.contact+1)*0x9e3779b97f4a7c15, x, y))
	}
	var weight float64
	last := -1
	for y := bounds.y0; y < bounds.y1; y++ {
		for x := bounds.x0; x < bounds.x1; x++ {
			if w := weightAt(x, y); w > 0 {
				weight += w
				last = y*s.width + x
			}
		}
	}
	if weight == 0 {
		return 0
	}
	var removed float64
	for y := bounds.y0; y < bounds.y1; y++ {
		for x := bounds.x0; x < bounds.x1; x++ {
			px, py := s.position(x, y)
			index := y*s.width + x
			cap := s.ceiling(tool, px, py)
			if s.heights[index] > cap {
				removed += s.heights[index] - cap
				s.heights[index] = cap
			}
		}
	}
	if removed == 0 {
		return 0
	}
	airborne := removed * airFraction
	deposited := removed - airborne
	remaining := deposited
	for y := bounds.y0; y < bounds.y1; y++ {
		for x := bounds.x0; x < bounds.x1; x++ {
			index := y*s.width + x
			if index == last {
				continue
			}
			amount := deposited * weightAt(x, y) / weight
			s.heights[index] += amount
			remaining -= amount
		}
	}
	s.heights[last] += remaining
	s.contact++
	return airborne * s.dx * s.dy
}

// relax exchanges sand between neighboring columns above the 30-degree repose
// slope. Every transfer preserves volume and respects every active tool.
func (s *sandField) relax(bounds sandBounds, tools []sandTool) {
	diagonal := math.Hypot(s.dx, s.dy)
	neighbors := [...]struct {
		x, y     int
		distance float64
	}{{1, 0, s.dx}, {0, 1, s.dy}, {1, 1, diagonal}, {-1, 1, diagonal}}
	for pass := range 2 {
		s.rng.Shuffle(len(neighbors), func(i, j int) { neighbors[i], neighbors[j] = neighbors[j], neighbors[i] })
		startX, endX, startY, endY, step := bounds.x0, bounds.x1, bounds.y0, bounds.y1, 1
		if pass == 1 {
			startX, endX, startY, endY, step = bounds.x1-1, bounds.x0-1, bounds.y1-1, bounds.y0-1, -1
		}
		for y := startY; y != endY; y += step {
			for x := startX; x != endX; x += step {
				for _, n := range neighbors {
					nx, ny := x+n.x, y+n.y
					if nx < 0 || nx >= s.width || ny < 0 || ny >= s.height {
						continue
					}
					s.transfer(y*s.width+x, ny*s.width+nx, n.distance, tools)
				}
			}
		}
	}
}

func (s *sandField) transfer(a, b int, distance float64, tools []sandTool) {
	if s.heights[a] < s.heights[b] {
		a, b = b, a
	}
	const repose = .5773502691896257
	excess := s.heights[a] - s.heights[b] - repose*distance
	if excess <= 0 {
		return
	}
	amount := math.Min(s.heights[a], excess*.25*(.85+.3*s.rng.Float64()))
	if len(tools) > 0 {
		x, y := s.position(b%s.width, b/s.width)
		for _, tool := range tools {
			amount = math.Min(amount, math.Max(0, s.ceiling(tool, x, y)-s.heights[b]))
		}
	}
	s.heights[a] -= amount
	s.heights[b] += amount
}

func (s *sandField) applyTool(tool sandTool) {
	s.displace(tool, 0)
	s.relax(s.bounds(tool.x, tool.y, tool.reach()+math.Max(s.dx, s.dy)), []sandTool{tool})
}

// moveTool samples the entire motion so fast playback cannot tunnel over sand.
func (s *sandField) moveTool(ctx context.Context, from, to sandTool) error {
	steps := max(1, int(math.Ceil(math.Hypot(to.x-from.x, to.y-from.y)/(math.Min(s.dx, s.dy)*.5))))
	for step := 1; step <= steps; step++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		t := float64(step) / float64(steps)
		tool := to
		tool.x, tool.y = from.x+(to.x-from.x)*t, from.y+(to.y-from.y)*t
		s.applyTool(tool)
	}
	return nil
}

// normal reads a visible subpixel; the halo supplies both central differences.
func (s *sandField) normal(x, y int) bannerVector {
	i := y*s.width + x
	return (bannerVector{-(s.heights[i+1] - s.heights[i-1]) / (2 * s.dx), -(s.heights[i+s.width] - s.heights[i-s.width]) / (2 * s.dy), 1}).unit()
}

const sandGrainGlyphs = ".,:`'"

type sandGrain struct {
	x, y, z, vx, vy, vz, volume float64
	glyph                       rune
}

func (s *sandField) sampleLocation(x, y float64) (int, float64, float64) {
	fx := (x+float64(s.size.width)*s.size.cellAspect/2)/s.dx + float64(s.padX) - .5
	fy := (y+float64(s.size.height)/2)/s.dy + float64(s.padY) - .5
	fx, fy = math.Max(0, math.Min(float64(s.width-1), fx)), math.Max(0, math.Min(float64(s.height-1), fy))
	ix, iy := min(s.width-2, int(math.Floor(fx))), min(s.height-2, int(math.Floor(fy)))
	return iy*s.width + ix, fx - float64(ix), fy - float64(iy)
}

func (s *sandField) heightAt(x, y float64) float64 {
	i, tx, ty := s.sampleLocation(x, y)
	return s.heights[i]*(1-tx)*(1-ty) + s.heights[i+1]*tx*(1-ty) + s.heights[i+s.width]*(1-tx)*ty + s.heights[i+s.width+1]*tx*ty
}

func (s *sandField) deposit(x, y, volume float64) {
	i, tx, ty := s.sampleLocation(x, y)
	amount := volume / (s.dx * s.dy)
	a, b, c := amount*(1-tx)*(1-ty), amount*tx*(1-ty), amount*(1-tx)*ty
	s.heights[i] += a
	s.heights[i+1] += b
	s.heights[i+s.width] += c
	s.heights[i+s.width+1] += amount - a - b - c
}

func (s *sandScene) impactLetter(index int) {
	title := bannerWordmark(s.field.size.width)
	letter := 0
	for column, char := range title {
		if char == ' ' {
			continue
		}
		if letter != index {
			letter++
			continue
		}
		x := (float64((s.field.size.width-len(title))/2+column) + .5 - float64(s.field.size.width)/2) * s.field.size.cellAspect
		y := float64(s.field.size.height/2) + .5 - float64(s.field.size.height)/2
		tool := sandTool{x: x, y: y, z: s.field.heightAt(x, y) - .08, halfX: .35 * s.field.size.cellAspect, halfY: .35}
		airborne := s.field.displace(tool, .1)
		s.field.relax(s.field.bounds(x, y, tool.reach()), []sandTool{tool})
		for n := range 4 {
			angle := float64(n)*math.Pi/2 + (s.field.rng.Float64()-.5)*.4
			dx, dy := math.Cos(angle), math.Sin(angle)
			speed := 2 + 2*s.field.rng.Float64()
			gx, gy := x+dx*.25*s.field.size.cellAspect, y+dy*.25
			s.grains[index*4+n] = sandGrain{x: gx, y: gy, z: s.field.heightAt(gx, gy) + .01, vx: dx * speed, vy: dy * speed, vz: 6 + 2*s.field.rng.Float64(), volume: airborne / 4, glyph: rune(sandGrainGlyphs[s.field.rng.IntN(len(sandGrainGlyphs))])}
		}
		return
	}
}

func (s *sandScene) stepGrains() {
	const dt = .05
	const gravity = 120.0
	for i := range s.grains {
		g := &s.grains[i]
		if g.volume == 0 {
			continue
		}
		g.x += g.vx * dt
		g.y += g.vy * dt
		g.z += g.vz*dt - .5*gravity*dt*dt
		g.vz -= gravity * dt
		if g.z <= s.field.heightAt(g.x, g.y) {
			s.field.deposit(g.x, g.y, g.volume)
			g.volume = 0
		}
	}
}

func (s *sandScene) visibleTitle() string {
	count := max(0, min(7, (s.frame-bannerLetterStart)/3+1))
	if s.frame < bannerLetterStart {
		count = 0
	}
	title := bannerWordmark(s.field.size.width)
	for i, char := range title {
		if char != ' ' {
			count--
			if count < 0 {
				return title[:i]
			}
		}
	}
	return title
}

func (s *sandScene) airborneAt(row, column int) (rune, bool) {
	for _, g := range s.grains {
		if g.volume == 0 {
			continue
		}
		x := int(math.Floor(g.x/s.field.size.cellAspect + float64(s.field.size.width)/2))
		y := int(math.Floor(g.y + float64(s.field.size.height)/2 - (g.z - s.field.heightAt(g.x, g.y))))
		if x == column && y == row {
			return g.glyph, true
		}
	}
	return 0, false
}

// sandNoise is stable at a location and never advances the physics generator.
func sandNoise(seed uint64, x, y int) float64 {
	value := seed ^ uint64(x)*0x9e3779b97f4a7c15 ^ uint64(y)*0xd1b54a32d192ed03
	value = (value ^ (value >> 30)) * 0xbf58476d1ce4e5b9
	value = (value ^ (value >> 27)) * 0x94d049bb133111eb
	value ^= value >> 31
	return float64(value>>11) * (1.0 / (1 << 53))
}

type bannerVector struct{ x, y, z float64 }

type bannerCell struct {
	glyph                  rune
	foreground, background uint8
}

func (v bannerVector) unit() bannerVector {
	length := math.Sqrt(v.x*v.x + v.y*v.y + v.z*v.z)
	return bannerVector{v.x / length, v.y / length, v.z / length}
}

// sandShade exposes diffuse lighting relative to flat sand, keeping it pale.
// Both vectors are unit length; surface height never determines brightness.
func sandShade(normal, light bannerVector) float64 {
	diffuse := max(0, normal.x*light.x+normal.y*light.y+normal.z*light.z)
	return max(220, min(252, 246+50*(diffuse-light.z)))
}

func sampleSand(field *sandField, row, column int, light bannerVector) [16]float64 {
	var samples [16]float64
	for sy := range 4 {
		for sx := range 4 {
			normal := field.normal(field.padX+column*4+sx, field.padY+row*4+sy)
			samples[sy*4+sx] = sandShade(normal, light)
		}
	}
	return samples
}

// fitBannerCell minimizes squared brightness error for a two-color block glyph.
// Mask bits identify quadrants in top-left, top-right, bottom-left, bottom-right order.
func fitBannerCell(samples [16]float64) bannerCell {
	glyphs := [...]rune{' ', '▘', '▝', '▀', '▖', '▌', '▞', '▛', '▗', '▚', '▐', '▜', '▄', '▙', '▟', '█'}
	var quadrants [4]float64
	var total float64
	for index, gray := range samples {
		quadrants[(index/8)*2+(index%4)/2] += gray / 4
		total += gray / 4
	}
	mean := math.Round(total / 4)
	best := bannerCell{'█', uint8(mean), uint8(mean)}
	var bestError float64
	for _, gray := range quadrants {
		bestError += (gray - mean) * (gray - mean)
	}
	for mask := 1; mask < 15; mask++ {
		var sum float64
		count := 0
		for quadrant, gray := range quadrants {
			if mask&(1<<quadrant) != 0 {
				sum += gray
				count++
			}
		}
		fg, bg := math.Round(sum/float64(count)), math.Round((total-sum)/float64(4-count))
		if fg > bg {
			continue
		}
		var fitError float64
		for quadrant, gray := range quadrants {
			prediction := bg
			if mask&(1<<quadrant) != 0 {
				prediction = fg
			}
			fitError += (gray - prediction) * (gray - prediction)
		}
		if fitError+1e-9 < bestError {
			bestError = fitError
			best = bannerCell{glyphs[mask], uint8(fg), uint8(bg)}
		}
	}
	return best
}

type sandPose struct {
	tool sandTool
	lift bool
}

// sandScene advances one deterministic trajectory over a persistent bed.
// Rendering and wall-clock pacing never change the physical update sequence.
type sandScene struct {
	field    *sandField
	rings    [][]sandPose
	frame    int
	points   []int
	tool     sandTool
	touching bool
	grains   [28]sandGrain
}

func newSandScene(size bannerSize, seed uint64) *sandScene {
	field := newSandField(size, seed)
	scene := &sandScene{field: field}
	halfWidth, halfHeight := float64(size.width)*size.cellAspect/2, float64(size.height)/2
	influence := 2 * sandFineRadius
	maxRadius := math.Hypot(halfWidth+influence, halfHeight+influence)
	spacing := math.Min(field.dx, field.dy) * .5
	for ringIndex, r := 0, 1.35; r <= maxRadius+.12; ringIndex, r = ringIndex+1, r+2.7 {
		amplitude := math.Min(.12, .005*r+.02)
		phaseA := 2 * math.Pi * sandNoise(seed, ringIndex, 1)
		phaseB := 2 * math.Pi * sandNoise(seed, ringIndex, 2)
		steps := int(math.Ceil(2 * math.Pi * r / spacing))
		var ring []sandPose
		lifted := true
		for i := 0; i <= steps; i++ {
			angle := 2 * math.Pi * float64(i) / float64(steps)
			radius := r + amplitude*(.6*math.Sin(2*angle+phaseA)+.4*math.Sin(3*angle+phaseB))
			tool := sandTool{x: radius * math.Sin(angle), y: -radius * math.Cos(angle), z: sandDepth, radius: sandFineRadius}
			if math.Abs(tool.x) > halfWidth+influence || math.Abs(tool.y) > halfHeight+influence {
				lifted = true
				continue
			}
			ring = append(ring, sandPose{tool, lifted})
			lifted = false
		}
		if len(ring) > 0 {
			scene.rings = append(scene.rings, ring)
		}
	}
	scene.points = make([]int, len(scene.rings))
	return scene
}

func (s *sandScene) advance(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.frame >= bannerFrames {
		return nil
	}
	next := s.frame + 1
	if next <= bannerRakeFrames {
		if err := s.drawCircles(ctx, next); err != nil {
			return err
		}
	} else if next <= bannerRakeFrames+bannerSweepFrames {
		if err := s.drawCenter(ctx, next); err != nil {
			return err
		}
	} else {
		s.touching = false
	}
	var active [2]sandTool
	count := 0
	if next <= bannerRakeFrames {
		for i, point := range s.points {
			if point > 0 && point < len(s.rings[i]) {
				active[count] = s.rings[i][point-1].tool
				count++
			}
		}
	} else if s.touching {
		active[0] = s.tool
		count = 1
	}

	if next >= bannerLetterStart && next < bannerLetterStart+21 && (next-bannerLetterStart)%3 == 0 {
		s.impactLetter((next - bannerLetterStart) / 3)
	}
	s.stepGrains()
	s.field.relax(sandBounds{0, 0, s.field.width, s.field.height}, active[:count])
	s.frame = next
	return nil
}

// sandEaseOut moves quickly at first and slows continuously to an exact stop.
func sandEaseOut(t float64) float64 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	remaining := 1 - t
	return 1 - remaining*remaining*remaining
}

// circleProgress gives neighboring circles a 25% overlap within the fixed phase.
func circleProgress(frame, index, count int) float64 {
	if count == 0 {
		return 0
	}
	if frame >= bannerRakeFrames {
		return 1
	}
	duration := float64(bannerRakeFrames) / (1 + .75*float64(count-1))
	start := float64(index) * .75 * duration
	return sandEaseOut((float64(frame) - start) / duration)
}

func (s *sandScene) drawCircles(ctx context.Context, frame int) error {
	for i, ring := range s.rings {
		limit := int(circleProgress(frame, i, len(s.rings)) * float64(len(ring)))
		for s.points[i] < limit {
			if err := ctx.Err(); err != nil {
				return err
			}
			point := s.points[i]
			pose := ring[point]
			if point == 0 || pose.lift {
				s.field.applyTool(pose.tool)
			} else if err := s.field.moveTool(ctx, ring[point-1].tool, pose.tool); err != nil {
				return err
			}
			s.points[i]++
		}
	}
	return nil
}

func (s *sandScene) drawCenter(ctx context.Context, frame int) error {
	halfWidth := float64(s.field.size.width) * s.field.size.cellAspect / 2
	extent := halfWidth + 3
	centerY := float64(s.field.size.height/2) + .5 - float64(s.field.size.height)/2
	phaseA := 2 * math.Pi * sandNoise(s.field.seed, 0, 3)
	phaseB := 2 * math.Pi * sandNoise(s.field.seed, 0, 4)
	toolAt := func(x float64) sandTool {
		wobble := .18*math.Sin(x*.18+phaseA) + .06*math.Sin(x*.43+phaseB)
		return sandTool{x: x, y: centerY + wobble, z: 2.4, halfX: .3, halfY: 2.25, roughness: .01}
	}
	if frame == bannerRakeFrames+1 {
		s.tool = toolAt(-extent)
		s.field.applyTool(s.tool)
	}
	progress := sandEaseOut(float64(frame-bannerRakeFrames) / bannerSweepFrames)
	targetX := -extent + 2*extent*progress
	fromX := s.tool.x
	// Sample the curve at physical substeps; shorter x steps leave room for lateral motion.
	steps := max(1, int(math.Ceil(math.Abs(targetX-fromX)/(.49*math.Min(s.field.dx, s.field.dy)))))
	for step := 1; step <= steps; step++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		x := fromX + (targetX-fromX)*float64(step)/float64(steps)
		s.tool = toolAt(x)
		s.field.applyTool(s.tool)
	}
	s.touching = frame < bannerRakeFrames+bannerSweepFrames
	return nil
}
