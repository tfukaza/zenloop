//go:build unix

package worker

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func ownProcessGroup(command *exec.Cmd) func() {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		return nil
	}
	return func() { _ = command.Cancel() }
}
