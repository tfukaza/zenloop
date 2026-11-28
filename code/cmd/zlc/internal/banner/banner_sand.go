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
