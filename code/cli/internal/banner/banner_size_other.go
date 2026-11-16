//go:build !darwin && !linux

package banner

import "os"

func queryBannerTerminal(*os.File) (int, int, float64, bool) {
	return 0, 0, 0, false
}
