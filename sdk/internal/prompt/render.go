// Package prompt renders resolved system guidance and runtime metadata.
package prompt

import (
	"encoding/xml"
	"strings"
)

func System(guidance, workingDir string) string {
	base := "<system-prompt>\n" + guidance + "\n</system-prompt>"
	if workingDir == "" {
		return base
	}
	return base + "\n<working-directory>\nWorking directory: " + Text(workingDir) + "\n</working-directory>"
}

func Text(parts ...string) string {
	var b strings.Builder
	for _, part := range parts {
		WriteText(&b, part)
	}
	return b.String()
}

func WriteText(b *strings.Builder, text string) {
	_ = xml.EscapeText(b, []byte(text))
}
