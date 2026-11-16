// Package testfixture supplies shared fixture builders for harness integration tests.
package testfixture

import "strings"

// RootYAML wraps agent-setting fragments in the current root document layout.
// Tests of root document decoding should use complete documents directly.
func RootYAML(fragment string) string {
	var defaults, session strings.Builder
	target := &defaults
	for _, line := range strings.Split(fragment, "\n") {
		if strings.HasPrefix(line, "clients:") || strings.HasPrefix(line, "credentials:") || strings.HasPrefix(line, "proxy:") {
			target = &session
		} else if line != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			target = &defaults
		}
		target.WriteString("  ")
		target.WriteString(line)
		target.WriteByte('\n')
	}
	result := "defaults:\n" + defaults.String()
	if strings.TrimSpace(defaults.String()) == "" {
		result = "defaults: {}\n"
	}
	if session.Len() > 0 {
		result += "session:\n" + session.String()
	}
	return result
}
