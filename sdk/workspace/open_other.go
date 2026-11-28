//go:build !unix

package workspace

import (
	"fmt"
	"os"
)

// open checks special files before opening where nonblocking Unix opens are not
// available. The caller verifies the opened handle before truncating a file.
func open(name string, flag int, perm os.FileMode) (*os.File, error) {
	info, err := os.Stat(name)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil && !info.Mode().IsRegular() && !info.IsDir() {
		return nil, fmt.Errorf("%s is not a regular file or directory", name)
	}
	return os.OpenFile(name, flag, perm)
}

func openRoot(root *os.Root, name string, flag int, perm os.FileMode) (*os.File, error) {
	return root.OpenFile(name, flag, perm)
}
