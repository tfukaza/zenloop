//go:build !darwin && !linux

package banner

import (
	"fmt"
	"os"
)

func prepareSandInput(*os.File) (func() error, error) {
	return nil, fmt.Errorf("interactive banner requires Linux or macOS")
}
func readSandInput(*os.File, []byte) (int, error) {
	return 0, fmt.Errorf("interactive banner requires Linux or macOS")
}
