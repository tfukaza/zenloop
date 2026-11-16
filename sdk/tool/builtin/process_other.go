//go:build !darwin && !linux

package builtin

import (
	"fmt"
	"os/exec"
)

func prepareProcess(*exec.Cmd) error { return fmt.Errorf("shell tool requires Linux or macOS") }
func stopProcessGroup(*exec.Cmd)     {}
