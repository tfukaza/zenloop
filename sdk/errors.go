package sdk

import (
	"errors"
	"fmt"
)

// This file declares every exported error value and error type of the package,
// and the unexported errors that more than one file returns. An unexported
// error with a single user lives beside that user.

var (
	ErrRunInterrupted    = errors.New("session run interrupted by shutdown")
	ErrResultUnavailable = errors.New("session result is only available in conversation history")
	ErrNotStarted        = errors.New("session has not started")
	ErrAgentDeleted      = errors.New("agent is deleted")
	ErrSessionClosed     = errors.New("session is closed")
	ErrBusy              = errors.New("agent already has an active task")
	ErrAgentFailed       = errors.New("agent cannot resume after a failed task")
	// ErrAgentStopped requires an explicit Start after task cancellation.
	ErrAgentStopped    = errors.New("agent is stopped; call Start to resume")
	ErrModelCallLimit  = errors.New("model-call limit exhausted")
	ErrInvalidResponse = errors.New("invalid model response")
	ErrOutputLimit     = errors.New("model output limit reached")
	ErrRefusal         = errors.New("model refused the request")
	ErrBlocked         = errors.New("model response blocked")
)

// ErrWorkCapacity means an active-work admission limit has been reached.
var ErrWorkCapacity = errors.New("background work capacity exceeded")

// ErrCheckpoint identifies a failed host checkpoint write.
var ErrCheckpoint = errors.New("session checkpoint")

// ErrEditorExpired indicates that an editor escaped its callback.
var ErrEditorExpired = errors.New("context editor is no longer active")

var errNilContext = errors.New("backend context is required")

type ConfigError struct{ Err error }

func (e *ConfigError) Error() string { return fmt.Sprintf("invalid configuration: %v", e.Err) }

func (e *ConfigError) Unwrap() error { return e.Err }

type ProviderError struct{ Err error }

func (e *ProviderError) Error() string { return fmt.Sprintf("model request failed: %v", e.Err) }

func (e *ProviderError) Unwrap() error { return e.Err }

// ContextEditError describes an unsupported or invalid list operation.
type ContextEditError struct{ Err error }

// Error returns the cause's message prefixed with "context edit: ".
func (e *ContextEditError) Error() string { return "context edit: " + e.Err.Error() }

// Unwrap returns Err. Causes produced by the SDK are descriptive and wrap no
// sentinel; detect a rejected edit with errors.As on *ContextEditError.
func (e *ContextEditError) Unwrap() error { return e.Err }

func editError(format string, args ...any) error {
	return &ContextEditError{fmt.Errorf(format, args...)}
}
