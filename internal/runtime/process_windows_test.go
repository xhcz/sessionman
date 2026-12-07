//go:build windows

package runtime

import (
	"os/exec"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestDetachSetsNewProcessGroup(t *testing.T) {
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	Detach(cmd)
	if cmd.SysProcAttr == nil {
		t.Fatal("Detach left SysProcAttr nil")
	}
	if cmd.SysProcAttr.CreationFlags&windows.CREATE_NEW_PROCESS_GROUP == 0 {
		t.Fatalf("CreationFlags = %#x, want CREATE_NEW_PROCESS_GROUP set", cmd.SysProcAttr.CreationFlags)
	}
	if !cmd.SysProcAttr.HideWindow {
		t.Fatal("Detach overwrote existing SysProcAttr fields")
	}
}

func TestPidAliveHandlesExitCodeStillActiveWhileHandleOpen(t *testing.T) {
	cmd := startHelperProcess(t, "exit259")
	pid := cmd.Process.Pid
	defer func() { _ = cmd.Wait() }()

	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatalf("OpenProcess(%d): %v", pid, err)
	}
	defer windows.CloseHandle(handle)

	status, err := windows.WaitForSingleObject(handle, 5000)
	if err != nil || status != windows.WAIT_OBJECT_0 {
		t.Fatalf("WaitForSingleObject(%d): status=%v err=%v", pid, status, err)
	}
	if PidAlive(pid) {
		t.Fatalf("PidAlive(%d) = true for exited process with exit code 259 while handle open, want false", pid)
	}
}
