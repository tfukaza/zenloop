package banner

import (
	"context"
	"math"
)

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
