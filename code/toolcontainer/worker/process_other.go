//go:build !unix

package worker

import "os/exec"

func ownProcessGroup(*exec.Cmd) func() { return func() {} }
