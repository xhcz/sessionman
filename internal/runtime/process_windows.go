//go:build windows

package runtime

import (
	"fmt"
	"io"
	"math"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const stillActive = 259

func setNewProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP
}

func configureProcessGroup(cmd *exec.Cmd) {
	configureOwnProcessGroup(cmd)
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		terminateDescendants(uint32(cmd.Process.Pid), false, nil)
		return cmd.Process.Kill()
	}
}

func configureOwnProcessGroup(cmd *exec.Cmd) {
	setNewProcessGroup(cmd)
	cmd.WaitDelay = 2 * time.Second
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// Detach puts a long-lived child into its own process group so host signals to the parent's
// group do not take it down; its own supervision decides when it dies.
func Detach(cmd *exec.Cmd) {
	setNewProcessGroup(cmd)
}

// killProcessTree terminates descendant processes before killing the root process, so wrappers
// like .cmd shims do not leave child agents running.
func killProcessTree(cmd *exec.Cmd, debug bool, log io.Writer) {
	if cmd.Process == nil {
		return
	}
	terminateDescendants(uint32(cmd.Process.Pid), debug, log)
	killProcessGroup(cmd)
}

func terminateDescendants(root uint32, debug bool, log io.Writer) {
	children, err := snapshotProcessChildren()
	if err != nil {
		if debug && log != nil {
			fmt.Fprintf(log, "debug killProcessTree snapshot failed: %v\n", err)
		}
		return
	}
	visited := map[uint32]bool{root: true}
	var walk func(uint32)
	walk = func(parent uint32) {
		for _, pid := range children[parent] {
			if pid == 0 || visited[pid] {
				continue
			}
			visited[pid] = true
			walk(pid)
			terminatePID(pid)
		}
	}
	walk(root)
}

func snapshotProcessChildren() (map[uint32][]uint32, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snapshot)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snapshot, &entry); err != nil {
		return nil, err
	}
	children := map[uint32][]uint32{}
	for {
		if entry.ProcessID != 0 && entry.ProcessID != entry.ParentProcessID {
			children[entry.ParentProcessID] = append(children[entry.ParentProcessID], entry.ProcessID)
		}
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			break
		}
	}
	return children, nil
}

func terminatePID(pid uint32) {
	handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return
	}
	defer windows.CloseHandle(handle)
	_ = windows.TerminateProcess(handle, 1)
}

// PidAlive reports whether the process with the given positive PID is still alive.
func PidAlive(pid int) bool {
	if pid <= 0 || pid > math.MaxUint32 {
		return false
	}
	canSync := true
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err == windows.ERROR_ACCESS_DENIED {
		canSync = false
		handle, err = windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		if err == windows.ERROR_ACCESS_DENIED {
			return true
		}
	}
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)

	var exitCode uint32
	if err := windows.GetExitCodeProcess(handle, &exitCode); err != nil {
		return false
	}
	if exitCode != stillActive {
		return false
	}
	if canSync {
		status, err := windows.WaitForSingleObject(handle, 0)
		if err == nil && status == windows.WAIT_OBJECT_0 {
			return false
		}
	}
	return true
}
