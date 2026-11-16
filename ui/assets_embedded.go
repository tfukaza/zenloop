//go:build zenloop_ui

package ui

import (
	"embed"
	"io/fs"
)

//go:embed web/dist
var compiled embed.FS

// Assets returns the compiled SPA filesystem.
func Assets() fs.FS { assets, _ := fs.Sub(compiled, "web/dist"); return assets }
