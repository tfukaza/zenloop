package providerutil

import (
	"strings"
	"time"
)

// ModelInputWindow returns a documented input limit without network access.
// Explicit input-only limits win. Alternate endpoints need explicit metadata;
// nominal vendor model names cannot establish an alternate server's limits.
// Sources and maintenance notes live in docs/compaction.md.
func ModelInputWindow(provider, id, baseURL, officialURL string, explicit int64, maxOutput int) int64 {
	if explicit > 0 {
		return explicit
	}
	if baseURL != "" && strings.TrimRight(baseURL, "/") != officialURL {
		return 0
	}
	id = strings.TrimPrefix(id, "models/")
	// Only recognized dated snapshots inherit an alias's documented window.
	for _, format := range []string{"2006-01-02", "20060102"} {
		suffix := len(format)
		if len(id) > suffix && id[len(id)-suffix-1] == '-' {
			if _, err := time.Parse(format, id[len(id)-suffix:]); err == nil {
				id = id[:len(id)-suffix-1]
				break
			}
		}
	}
	var shared, input int64
	switch provider {
	case "openai":
		switch id {
		case "gpt-5":
			shared = 400000
		case "gpt-5.4":
			shared = 1050000
		case "gpt-4.1":
			shared = 1047576
		case "gpt-4o":
			shared = 128000
		}
	case "anthropic":
		switch id {
		case "claude-opus-4-6", "claude-opus-4-7", "claude-opus-4-8", "claude-opus-5", "claude-opus-5-5", "claude-sonnet-4-6", "claude-sonnet-5", "claude-sonnet-5-5", "claude-haiku-5-5", "claude-fable-5", "claude-fable-5-1", "claude-mythos-5", "claude-mythos-5-1", "claude-mythos-preview":
			shared = 1000000
		case "claude-opus-4", "claude-opus-4-1", "claude-opus-4-5", "claude-sonnet-4", "claude-sonnet-4-5", "claude-haiku-4-5", "claude-3-7-sonnet", "claude-3-5-sonnet", "claude-3-5-haiku", "claude-3-opus", "claude-3-sonnet", "claude-3-haiku":
			shared = 200000
		}
	case "google":
		switch id {
		case "gemini-2.5-pro", "gemini-2.5-flash", "gemini-2.5-flash-lite", "gemini-3-pro-preview", "gemini-3-flash-preview", "gemini-3.8-flash":
			input = 1048576
		case "gemini-4-argon":
			shared = 1048576
		}
	case "inception":
		switch id {
		case "mercury", "mercury-coder", "mercury-2", "mercury-voice":
			shared = 128000
		case "mercury-2.5":
			shared = 260000
		case "mercury-3":
			shared = 1000000
		}
	}
	if shared > 0 {
		return max(0, shared-int64(maxOutput))
	}
	return input
}
