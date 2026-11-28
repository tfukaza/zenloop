package banner

import "math"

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
