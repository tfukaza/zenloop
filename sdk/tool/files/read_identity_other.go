//go:build !unix

package files

import "os"

// Other platforms retain size/time checks; Unix additionally checks device/inode.
func readFileIdentity(os.FileInfo) (uint64, uint64) { return 0, 0 }
