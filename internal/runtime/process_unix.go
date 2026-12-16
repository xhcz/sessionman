//go:build !windows

package runtime

import (
	"context"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func configureProcessGroup(cmd *exec.Cmd) {
	configureOwnProcessGroup(cmd)
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}

func configureOwnProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// Detach puts a long-lived child into its own process group so host signals to the parent's
// group do not take it down; its own supervision decides when it dies.
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

const leasedDaemonArg0 = "sessionman-leased-daemon"

func DetachLeased(cmd *exec.Cmd) {
	cmd.Args[0] = leasedDaemonArg0
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func startStreamProcess(cmd *exec.Cmd, ownTree bool) (func(), error) { return nil, cmd.Start() }

// Native tools may create their own process groups, so group cancellation alone leaves them alive.
func killProcessTree(cmd *exec.Cmd, debug bool, log io.Writer) {
	if cmd.Process == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	result, err := exec.CommandContext(ctx, "ps", "-ww", "-axo", "pid=,ppid=,args=").Output()
	if err == nil {
		children := map[int][]int{}
		commands := map[int]string{}
		for _, line := range strings.Split(string(result), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 3 {
				continue
			}
			pid, e1 := strconv.Atoi(fields[0])
			ppid, e2 := strconv.Atoi(fields[1])
			if e1 == nil && e2 == nil {
				children[ppid] = append(children[ppid], pid)
				commands[pid] = strings.Join(fields[2:], " ")
			}
		}
		// A leased daemon starts a separate session. Killing its parent turn must
		// still reap ordinary tools, including tools in their own process groups.
		var killChildren func(int)
		killChildren = func(parent int) {
			for _, pid := range children[parent] {
				if strings.HasPrefix(commands[pid], leasedDaemonArg0+" mcp __daemon --home ") {
					if sid, err := unix.Getsid(pid); err == nil && sid == pid {
						continue
					}
				}
				killChildren(pid)
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		killChildren(cmd.Process.Pid)
	}
	killProcessGroup(cmd)
}

// PidAlive reports whether the process with the given positive PID is still alive.
func PidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func envKey(name string) string { return name }

func applyNativeProfile(map[string]string, string) error { return nil }
