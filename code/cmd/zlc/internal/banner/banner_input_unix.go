//go:build darwin || linux

package banner

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"unsafe"
)

func sandTermios(file *os.File, request uintptr, state *syscall.Termios) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), request, uintptr(unsafe.Pointer(state)))
	if errno != 0 {
		return errno
	}
	return nil
}

func prepareSandInput(file *os.File) (func() error, error) {
	var original syscall.Termios
	if err := sandTermios(file, sandGetTermios, &original); err != nil {
		return nil, fmt.Errorf("interactive banner requires terminal stdin: %w", err)
	}
	raw := original
	raw.Iflag &^= syscall.BRKINT | syscall.ICRNL | syscall.INPCK | syscall.ISTRIP | syscall.IXON
	raw.Lflag &^= syscall.ECHO | syscall.ICANON | syscall.IEXTEN | syscall.ISIG
	raw.Cflag &^= syscall.CSIZE | syscall.PARENB
	raw.Cflag |= syscall.CS8
	raw.Cc[syscall.VMIN] = 1
	raw.Cc[syscall.VTIME] = 0
	if err := sandTermios(file, sandSetTermios, &raw); err != nil {
		return nil, err
	}
	return func() error { return sandTermios(file, sandSetTermios, &original) }, nil
}

type sandPollFD struct {
	fd              int32
	events, revents int16
}

func readSandInput(file *os.File, p []byte) (int, error) {
	fd := sandPollFD{fd: int32(file.Fd()), events: 1} // POLLIN
	if err := pollSandInput(&fd); err != nil {
		if errors.Is(err, syscall.EINTR) {
			return 0, nil
		}
		return 0, err
	}
	if fd.revents&1 != 0 {
		n, err := syscall.Read(int(fd.fd), p)
		if errors.Is(err, syscall.EINTR) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		if n == 0 {
			return 0, io.EOF
		}
		return n, err
	}
	if fd.revents != 0 {
		return 0, io.EOF
	}
	return 0, nil
}
