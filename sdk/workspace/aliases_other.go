//go:build !unix

package workspace

import "io/fs"

func hasAliases(fs.FileInfo) bool { return true }
