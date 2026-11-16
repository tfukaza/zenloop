package banner

import "math"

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
