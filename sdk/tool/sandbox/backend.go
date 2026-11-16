package sandbox

import (
	"context"
	"io"
)

// Backend launches fresh isolated runners speaking the protocol documented in
// docs/sandbox-execution.md. Implementations are trusted enforcement code: they
// must separate host credentials, restrict filesystem and network access, and
// reliably stop invocation descendants. Resource controls are backend-specific.
// Backends must support concurrent Start calls and own immutable configuration.
type Backend interface {
	// Start sets the runner's working directory to its view of workspace and returns
	// protocol-only streams. Cancellation must interrupt startup. On error Start
	// returns no process and cleans up partial resources, even after cancellation.
	Start(ctx context.Context, workspace string) (Process, error)
}

// Process owns one runner and all resources started by Backend.Start. Its nonnil
// streams must support concurrent Close and blocked I/O; closing them unblocks I/O.
// Canceling the Start context must stop execution. The executor closes streams
// on exit or cancellation, then calls Close after joining trusted host calls.
type Process interface {
	Stdin() io.WriteCloser
	Stdout() io.ReadCloser
	// Close starts cleanup and waits up to ctx's deadline. Successful cleanup stops
	// descendants, joins owned work, and releases resources. It is idempotent;
	// after a wait timeout cleanup remains owned and bounded. Errors must identify
	// resources requiring recovery without exposing host secrets.
	Close(ctx context.Context) error
}
