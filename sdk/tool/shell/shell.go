// Package shell implements the optional Bash tool and its command result.
package shell

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/tfukaza/zenloop/sdk/tool"
)

//go:generate go run github.com/tfukaza/zenloop/sdk/cmd/zenloop-toolgen .

const DefaultMaxOutputBytes = 64 << 10

const (
	ShellName        = "bash"
	ShellDescription = "Run a command with bash --noprofile --norc -c. Returns JSON with stdout, stderr, exit_code, and truncation flags. Commands start in the session working directory, inherit process permissions and environment, and may access files outside the workspace."
)

type Shell struct {
	MaxOutputBytes int
}

type ShellInput struct {
	Command string `json:"command" description:"Shell command with host access"`
}

// ShellOutput contains captured Bash streams, exit status, and truncation flags.
type ShellOutput struct {
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	ExitCode        int    `json:"exit_code"`
	StdoutTruncated bool   `json:"stdout_truncated"`
	StderrTruncated bool   `json:"stderr_truncated"`
}

func (s Shell) Run(ctx tool.Context, args ShellInput) (*ShellOutput, error) {

	if strings.TrimSpace(args.Command) == "" {
		return nil, fmt.Errorf("command is required")
	}
	if ctx.Files == nil || ctx.Files.WorkingDir() == "" {
		return nil, fmt.Errorf("session filesystem is required")
	}
	dir := ctx.Files.WorkingDir()
	limit := s.MaxOutputBytes
	if limit == 0 {
		limit = DefaultMaxOutputBytes
	}
	if limit < 1 {
		return nil, fmt.Errorf("output limit must be positive")
	}
	stdout, stderr := &capture{limit: limit}, &capture{limit: limit}
	cmd := exec.CommandContext(ctx, "bash", "--noprofile", "--norc", "-c", args.Command)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, stdout, stderr
	cmd.WaitDelay = 250 * time.Millisecond
	if err := prepareProcess(cmd); err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer stopProcessGroup(cmd)
	err := cmd.Wait()
	out := &ShellOutput{Stdout: stdout.buf.String(), Stderr: stderr.buf.String(), ExitCode: cmd.ProcessState.ExitCode(), StdoutTruncated: stdout.truncated, StderrTruncated: stderr.truncated}
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return out, fmt.Errorf("command exited with code %d", out.ExitCode)
		}
		return out, err
	}
	return out, nil
}

// capture always consumes the entire write, retaining only the configured prefix.
// Separate stdout/stderr writers are each owned by one os/exec copy goroutine.
type capture struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *capture) Write(p []byte) (int, error) {
	n := len(p)
	keep := min(n, c.limit-c.buf.Len())
	_, _ = c.buf.Write(p[:keep])
	if keep < n {
		c.truncated = true
	}
	return n, nil
}
