package banner

// sandNoise is stable at a location and never advances the physics generator.
func sandNoise(seed uint64, x, y int) float64 {
	value := seed ^ uint64(x)*0x9e3779b97f4a7c15 ^ uint64(y)*0xd1b54a32d192ed03
	value = (value ^ (value >> 30)) * 0xbf58476d1ce4e5b9
	value = (value ^ (value >> 27)) * 0x94d049bb133111eb
	value ^= value >> 31
	return float64(value>>11) * (1.0 / (1 << 53))
}
