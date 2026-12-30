package sdk

import (
	"encoding/xml"
	"strings"
)

func writePromptText(b *strings.Builder, text string) {
	_ = xml.EscapeText(b, []byte(text))
}

func runtimeText(parts ...string) string {
	var b strings.Builder
	for _, part := range parts {
		writePromptText(&b, part)
	}
	return b.String()
}
