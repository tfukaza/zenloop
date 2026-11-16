// Package provider defines errors shared by Zenloop's HTTP provider adapters.
package provider

import (
	"errors"
	"fmt"
)

// ErrResponseTooLarge means a provider response exceeded the 32 MiB body limit.
// Adapters apply this limit to successful, counting, and error responses.
var ErrResponseTooLarge = errors.New("provider response exceeds 32 MiB limit")

// APIError describes an unsuccessful provider HTTP response. Transport and
// cancellation failures retain their original error identities instead.
type APIError struct {
	Provider   string
	StatusCode int
	RequestID  string
	Type       string
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s API: HTTP %d: %s", e.Provider, e.StatusCode, e.Message)
}
