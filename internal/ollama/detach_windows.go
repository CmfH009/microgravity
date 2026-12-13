//go:build windows

package ollama

import (
	"os/exec"
	"syscall"
)

const (
	winDetachedProcess     = 0x00000008
	winCreateNewProcessGrp = 0x00000200
)

func detachOllamaProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: winDetachedProcess | winCreateNewProcessGrp,
	}
}
