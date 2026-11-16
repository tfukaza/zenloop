// Package credential reads API keys from host-owned external sources.
package credential

import (
	"context"
	"errors"
	"strings"
)

// MaxBytes bounds credential values, before trimming.
const MaxBytes = 64 << 10

// Validate trims surrounding whitespace and rejects empty, oversized, or
// multiline credentials. Its errors never contain the supplied value.
func Validate(key string) (string, error) {
	if len(key) > MaxBytes {
		return "", errors.New("credential exceeds 64 KiB")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", errors.New("credential is empty")
	}
	for _, c := range key {
		if c < 0x20 || c == 0x7f {
			return "", errors.New("credential contains control characters")
		}
	}
	return key, nil
}

func checkContext(ctx context.Context) error {
	if ctx == nil {
		return errors.New("credential context is required")
	}
	return ctx.Err()
}
