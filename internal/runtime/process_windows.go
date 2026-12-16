package runtime

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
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

func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
}

func DetachLeased(cmd *exec.Cmd) {
	Detach(cmd)
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_BREAKAWAY_FROM_JOB
}

func killProcessTree(cmd *exec.Cmd, debug bool, log io.Writer) { killProcessGroup(cmd) }

// os/exec closes the primary thread handle. Start suspended, assign the job,
// then resume the sole initial thread so no descendant can escape enrollment.
func startStreamProcess(cmd *exec.Cmd, ownTree bool) (func(), error) {
	if !ownTree {
		return nil, cmd.Start()
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	var once sync.Once
	closeJob := func() { once.Do(func() { windows.CloseHandle(job) }) }
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		closeJob()
		return nil, err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	if err = cmd.Start(); err != nil {
		closeJob()
		return nil, err
	}
	pid := uint32(cmd.Process.Pid)
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err == nil {
		err = windows.AssignProcessToJobObject(job, process)
		windows.CloseHandle(process)
	}
	if err == nil {
		err = resumeInitialThread(pid)
	}
	if err != nil {
		cmd.Process.Kill()
		closeJob()
		cmd.Wait()
		return nil, fmt.Errorf("start native process in job: %w", err)
	}
	return closeJob, nil
}

func resumeInitialThread(pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	var thread windows.ThreadEntry32
	thread.Size = uint32(unsafe.Sizeof(thread))
	for err = windows.Thread32First(snapshot, &thread); err == nil; err = windows.Thread32Next(snapshot, &thread) {
		if thread.OwnerProcessID != pid {
			continue
		}
		h, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, thread.ThreadID)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(h)
		_, err = windows.ResumeThread(h)
		return err
	}
	return err
}

func PidAlive(pid int) bool {
	if pid <= 0 || int64(pid) > 1<<32-1 {
		return false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return err == windows.ERROR_ACCESS_DENIED
	}
	defer windows.CloseHandle(handle)
	var code uint32
	return windows.GetExitCodeProcess(handle, &code) == nil && code == uint32(windows.STATUS_PENDING) // STILL_ACTIVE
}

func envKey(name string) string { return strings.ToUpper(name) }

// Codex uses the Windows known folder even when USERPROFILE was redirected.
// An explicit CODEX_HOME must already exist before Codex will open it.
func applyNativeProfile(env map[string]string, agent string) error {
	profile := env["USERPROFILE"]
	if agent != "codex" || env["CODEX_HOME"] != "" || !filepath.IsAbs(profile) {
		return nil
	}
	native, _ := windows.KnownFolderPath(windows.FOLDERID_Profile, 0)
	if strings.EqualFold(filepath.Clean(native), filepath.Clean(profile)) {
		return nil
	}
	home := filepath.Join(profile, ".codex")
	if err := os.MkdirAll(home, 0700); err != nil {
		return err
	}
	env["CODEX_HOME"] = home
	return nil
}
