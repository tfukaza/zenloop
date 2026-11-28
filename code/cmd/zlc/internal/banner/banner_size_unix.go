//go:build darwin || linux

package banner

import (
	"os"
	"syscall"
	"unsafe"
)

// queryBannerTerminal reads TIOCGWINSZ from stdout without subprocesses or
// terminal queries on stdin. The kernel's winsize contains four uint16 fields.
func queryBannerTerminal(file *os.File) (width, height int, aspect float64, ok bool) {
	var size struct{ rows, columns, xPixels, yPixels uint16 }
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&size)))
	if errno != 0 || size.columns == 0 || size.rows == 0 {
		return 0, 0, 0, false
	}
	aspect = 0.5
	if size.xPixels > 0 && size.yPixels > 0 {
		aspect = (float64(size.xPixels) / float64(size.columns)) / (float64(size.yPixels) / float64(size.rows))
	}
	return int(size.columns), int(size.rows), aspect, true
}
