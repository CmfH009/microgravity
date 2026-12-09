//go:build windows

package router

import (
	"os/exec"
	"syscall"
)

const (
	winDetachedProcess      = 0x00000008
	winCreateNewProcessGrp  = 0x00000200
)

func detachMagnitudeProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: winDetachedProcess | winCreateNewProcessGrp,
	}
}
