package sdk

import (
	"errors"
	"fmt"
)

var (
	ErrNotStarted       = errors.New("session has not started")
	ErrParentNotStarted = errors.New("parent session has not started")
	ErrAgentDeleted     = errors.New("agent is deleted")
	ErrSessionClosed    = errors.New("session is closed")
	ErrBusy             = errors.New("agent already has an active task")
	ErrAgentFailed      = errors.New("agent cannot resume after a failed task")
	// ErrAgentStopped requires an explicit Start after task cancellation.
	ErrAgentStopped    = errors.New("agent is stopped; call Start to resume")
	ErrModelCallLimit  = errors.New("model-call limit exhausted")
	ErrInvalidResponse = errors.New("invalid model response")
	ErrOutputLimit     = errors.New("model output limit reached")
	ErrRefusal         = errors.New("model refused the request")
	ErrBlocked         = errors.New("model response blocked")
)

type ConfigError struct{ Err error }

func (e *ConfigError) Error() string { return fmt.Sprintf("invalid configuration: %v", e.Err) }
func (e *ConfigError) Unwrap() error { return e.Err }

type ProviderError struct{ Err error }

func (e *ProviderError) Error() string { return fmt.Sprintf("model request failed: %v", e.Err) }
func (e *ProviderError) Unwrap() error { return e.Err }
