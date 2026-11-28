//go:build !darwin && !linux && !dragonfly && !freebsd && !netbsd && !openbsd && !solaris

package sessionlog

import (
	"errors"
	"os"
)

func acquireLock(string) (*os.File, error) {
	return nil, errors.New("session storage is unavailable on this platform")
}

func openFile(path string, flags int) (*os.File, error) {
	return os.OpenFile(path, flags, 0600)
}
