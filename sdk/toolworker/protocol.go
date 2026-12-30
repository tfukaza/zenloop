package toolworker

import (
	"crypto/sha256"
	"encoding/json"

	"github.com/tfukaza/zenloop/sdk/tool"
)

// Generated protocol files are checked in. The script requires protoc 29.3 on
// PATH and installs the Go plugin versions it pins into a temporary directory.
//go:generate sh generate-worker-protocol.sh

const protocolVersion = 1

// gRPC metadata keys exchanged between Client and Server.
const (
	maxPayloadHeader = "zenloop-max-payload"
	nestedToolHeader = "zenloop-nested-tool"
	fileScopeHeader  = "zenloop-files-bin"
)

// Execution states reported in ExecutionStatus.State.
const (
	ExecutionRunning   = "running"
	ExecutionSucceeded = "succeeded"
	ExecutionFailed    = "failed"
	ExecutionCanceled  = "canceled"
)

// ExecutionStatus is retained until the session closes. Unknown IDs and lost
// sessions return errors, which do not prove an execution never occurred. A failed
// execution may already have produced side effects before returning an error.
type ExecutionStatus struct{ State string }

func fingerprint(t tool.Tool) ([]byte, error) {
	d := t.Definition()
	foreground := false
	if p, ok := t.(interface{ RequiresForeground() bool }); ok {
		foreground = p.RequiresForeground()
	}
	data, err := json.Marshal(struct {
		Name       string
		Parameters map[string]any
		Output     map[string]any
		Foreground bool
	}{d.Name, d.Parameters, d.OutputSchema, foreground})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	return sum[:], nil
}
