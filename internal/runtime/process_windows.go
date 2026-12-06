package runtime

import (
	"io"
	"os/exec"
	"time"
)

func configureProcessGroup(cmd *exec.Cmd) {
	configureOwnProcessGroup(cmd)
}

func configureOwnProcessGroup(cmd *exec.Cmd) {
	cmd.WaitDelay = 2 * time.Second
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func Detach(cmd *exec.Cmd) {}

func killProcessTree(cmd *exec.Cmd, debug bool, log io.Writer) { killProcessGroup(cmd) }

// PidAlive conservatively reports true on Windows when a positive PID is provided;
// idle TTL still bounds daemon lifetime.
func PidAlive(pid int) bool {
	return pid > 0
}
