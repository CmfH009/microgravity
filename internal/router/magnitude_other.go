//go:build !windows

package router

import (
	"os/exec"
	"syscall"
)

func detachMagnitudeProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true,
	}
}
