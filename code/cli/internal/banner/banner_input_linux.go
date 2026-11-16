package banner

import (
	"syscall"
	"unsafe"
)

const sandGetTermios = syscall.TCGETS
const sandSetTermios = syscall.TCSETS

func pollSandInput(fd *sandPollFD) error {
	timeout := syscall.Timespec{Nsec: 50_000_000}
	_, _, errno := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(fd)), 1, uintptr(unsafe.Pointer(&timeout)), 0, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}
