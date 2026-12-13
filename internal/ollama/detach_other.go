//go:build !windows

package ollama

import (
	"os/exec"
	"syscall"
)

func detachOllamaProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true,
	}
}
