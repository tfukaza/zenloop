//go:build unix

package workspace

import (
	"os"
	"syscall"
)

// open avoids blocking on a FIFO before the caller can verify its file type.
func open(name string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(name, flag|syscall.O_NONBLOCK, perm)
}

func openRoot(root *os.Root, name string, flag int, perm os.FileMode) (*os.File, error) {
	return root.OpenFile(name, flag|syscall.O_NONBLOCK, perm)
}
