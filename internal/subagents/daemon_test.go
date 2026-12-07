package subagents

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const subagentTestHelperEnv = "SM_SUBAGENT_TEST_HELPER"

func TestSubagentHelperProcess(t *testing.T) {
	if os.Getenv(subagentTestHelperEnv) != "exit" {
		return
	}
	os.Exit(0)
}

func deadChildPID(t *testing.T) int {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestSubagentHelperProcess$")
	cmd.Env = append(os.Environ(), subagentTestHelperEnv+"=exit")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Wait()
	return pid
}

func TestDaemonWatchOwnerLiveAndDead(t *testing.T) {
	t.Run("stays alive while owner PID is live", func(t *testing.T) {
		home := t.TempDir()
		id := "ax-live-owner"
		dir := AgentDir(home, id)
		sock := socketPath(dir, id)
		t.Cleanup(func() { _ = os.Remove(sock) })
		meta := AgentMeta{
			ID:       id,
			OwnerID:  "owner-live",
			OwnerPID: os.Getpid(),
			Socket:   sock,
		}
		if err := WriteMeta(dir, meta); err != nil {
			t.Fatalf("WriteMeta: %v", err)
		}
		d := &Daemon{Home: home, Dir: dir, Linger: 30 * time.Second, ownerPoll: 20 * time.Millisecond}
		done := make(chan error, 1)
		go func() { done <- RunDaemon(d) }()

		deadline := time.Now().Add(3 * time.Second)
		for {
			if _, err := controlCall(sock, controlRequest{Op: "status"}); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("daemon control socket did not come up")
			}
			time.Sleep(15 * time.Millisecond)
		}

		// Wait across several ownerPoll intervals to confirm watchOwner does not kill a live owner's daemon.
		select {
		case err := <-done:
			t.Fatalf("daemon exited prematurely while owner PID %d was live (err=%v)", os.Getpid(), err)
		case <-time.After(150 * time.Millisecond):
		}

		resp, err := controlCall(sock, controlRequest{Op: "status"})
		if err != nil || resp.State != "idle" {
			t.Fatalf("expected daemon still idle after owner watch ticks; resp=%+v err=%v", resp, err)
		}

		if _, err := controlCall(sock, controlRequest{Op: "stop"}); err != nil {
			t.Fatalf("stop daemon: %v", err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("RunDaemon returned error on stop: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("daemon did not exit after stop")
		}
		if _, err := os.Stat(filepath.Join(dir, "daemon.pid")); !os.IsNotExist(err) {
			t.Fatalf("expected daemon.pid to be removed on exit, stat err=%v", err)
		}
	})

	t.Run("exits when owner PID is dead", func(t *testing.T) {
		home := t.TempDir()
		id := "ax-dead-owner"
		dir := AgentDir(home, id)
		sock := socketPath(dir, id)
		t.Cleanup(func() { _ = os.Remove(sock) })
		meta := AgentMeta{
			ID:       id,
			OwnerID:  "owner-dead",
			OwnerPID: deadChildPID(t),
			Socket:   sock,
		}
		if err := WriteMeta(dir, meta); err != nil {
			t.Fatalf("WriteMeta: %v", err)
		}
		d := &Daemon{Home: home, Dir: dir, Linger: 30 * time.Second, ownerPoll: 20 * time.Millisecond}
		done := make(chan error, 1)
		go func() { done <- RunDaemon(d) }()

		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("RunDaemon returned error: %v", err)
			}
		case <-time.After(3 * time.Second):
			_, _ = controlCall(sock, controlRequest{Op: "stop"})
			t.Fatal("daemon did not exit after owner PID died")
		}
	})
}

func TestConnectionsFiltersLiveAndDeadPIDs(t *testing.T) {
	home := t.TempDir()
	connDir := filepath.Join(home, ".local", "state", "sessionman", "connections")
	if err := os.MkdirAll(connDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeConn := func(name string, c Connection) {
		t.Helper()
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(connDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeConn("live.json", Connection{ID: "conn-live", PID: os.Getpid()})
	writeConn("dead.json", Connection{ID: "conn-dead", PID: deadChildPID(t)})

	got := Connections(home)
	if len(got) != 1 || got[0].ID != "conn-live" {
		t.Fatalf("Connections() = %+v, want single live connection conn-live", got)
	}
}
