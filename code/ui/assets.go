//go:build !zenloop_ui

package ui

import "io/fs"

// Assets returns nil unless built with the compiled frontend.
func Assets() fs.FS { return nil }
