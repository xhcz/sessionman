package runtime

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testHelperEnv = "SM_RUNTIME_TEST_HELPER"

func TestProcessHelper(t *testing.T) {
	mode := os.Getenv(testHelperEnv)
	if mode == "" {
		return
	}
	switch mode {
	case "sleep":
		time.Sleep(30 * time.Second)
	case "exit259":
		os.Exit(259)
	case "spawn-child":
		exe, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		child := exec.Command(exe, "-test.run=^TestProcessHelper$")
		child.Env = append(os.Environ(), testHelperEnv+"=sleep")
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		fmt.Printf("GRANDCHILD=%d\n", child.Process.Pid)
		time.Sleep(30 * time.Second)
	}
	os.Exit(0)
}

func startHelperProcess(t *testing.T, mode string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestProcessHelper$")
	cmd.Env = append(os.Environ(), testHelperEnv+"="+mode)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper (%s): %v", mode, err)
	}
	return cmd
}

func TestPidAlive(t *testing.T) {
	if PidAlive(0) {
		t.Fatal("PidAlive(0) = true, want false")
	}
	if PidAlive(-1) {
		t.Fatal("PidAlive(-1) = true, want false")
	}
	if !PidAlive(os.Getpid()) {
		t.Fatalf("PidAlive(os.Getpid()=%d) = false, want true", os.Getpid())
	}

	cmd := startHelperProcess(t, "sleep")
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	if !PidAlive(pid) {
		t.Fatalf("PidAlive(live child %d) = false, want true", pid)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill child %d: %v", pid, err)
	}
	_ = cmd.Wait()
	cmd.Process = nil

	if PidAlive(pid) {
		t.Fatalf("PidAlive(exited child %d) = true, want false", pid)
	}

	exit259 := startHelperProcess(t, "exit259")
	exit259PID := exit259.Process.Pid
	_ = exit259.Wait()
	if PidAlive(exit259PID) {
		t.Fatalf("PidAlive(exit-259 child %d) = true, want false", exit259PID)
	}
}

func TestKillProcessTree(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	stream, err := (ExecRunner{}).StartStream(CommandPlan{
		Executable: exe,
		Args:       []string{"-test.run=^TestProcessHelper$"},
		Env:        map[string]string{testHelperEnv: "spawn-child"},
	})
	if err != nil {
		t.Fatalf("StartStream: %v", err)
	}
	parentPID := stream.PID()
	var grandchildPID int
	t.Cleanup(func() {
		stream.Kill()
		_ = stream.Wait()
		if grandchildPID > 0 {
			if p, err := os.FindProcess(grandchildPID); err == nil {
				_ = p.Kill()
			}
		}
	})

	deadline := time.After(5 * time.Second)
	for grandchildPID == 0 {
		select {
		case line, ok := <-stream.Lines():
			if !ok {
				t.Fatalf("helper exited before reporting grandchild PID; stderr=%s", stream.Stderr())
			}
			if raw, ok := strings.CutPrefix(strings.TrimSpace(line), "GRANDCHILD="); ok {
				parsed, err := strconv.Atoi(raw)
				if err != nil || parsed <= 0 {
					t.Fatalf("invalid grandchild PID line %q", line)
				}
				grandchildPID = parsed
			}
		case <-deadline:
			t.Fatalf("timed out waiting for grandchild PID; stderr=%s", stream.Stderr())
		}
	}

	if !PidAlive(parentPID) || !PidAlive(grandchildPID) {
		t.Fatalf("expected parent %d and grandchild %d alive before kill", parentPID, grandchildPID)
	}

	stream.Kill()
	_ = stream.Wait()

	waitDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitDeadline) {
		if !PidAlive(parentPID) && !PidAlive(grandchildPID) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("process tree survived Kill: parentAlive=%v grandchildAlive=%v", PidAlive(parentPID), PidAlive(grandchildPID))
}
