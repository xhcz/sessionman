package clibin

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// Background prevents console allocation for noninteractive CLI subprocesses.
func Background(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}
