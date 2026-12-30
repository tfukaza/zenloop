package toolworker

import (
	"fmt"
)

// ToolError is an error returned by a worker tool, possibly with partial data.
type ToolError struct{ Message string }

func (e *ToolError) Error() string { return e.Message }

// InvocationError identifies an execution whose RPC failed. OutcomeUnknown means
// the tool may have executed; callers must inspect state rather than replay it.
type InvocationError struct {
	ExecutionID    string
	OutcomeUnknown bool
	Err            error
}

func (e *InvocationError) Error() string {
	return fmt.Sprintf("worker execution %s: %v", e.ExecutionID, e.Err)
}

func (e *InvocationError) Unwrap() error { return e.Err }
