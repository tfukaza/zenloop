package banner

import (
	"syscall"
	"unsafe"
)

const sandGetTermios = syscall.TIOCGETA
const sandSetTermios = syscall.TIOCSETA

func pollSandInput(fd *sandPollFD) error {
	_, _, errno := syscall.Syscall(syscall.SYS_POLL, uintptr(unsafe.Pointer(fd)), 1, 50)
	if errno != 0 {
		return errno
	}
	return nil
}
