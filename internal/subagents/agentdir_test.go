package subagents

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestStopOwnedAgentsCleansUpStoppedDaemon(t *testing.T) {
	home := t.TempDir()
	ownerID := "outer-test-owner"
	agentID := "ax-stopped-1"
	dir := AgentDir(home, agentID)
	meta := AgentMeta{
		ID:      agentID,
		OwnerID: ownerID,
		Socket:  filepath.Join(dir, "control.sock"),
	}
	if err := WriteMeta(dir, meta); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}

	if err := StopOwnedAgents(home, ownerID); err != nil {
		t.Fatalf("StopOwnedAgents with missing control.sock: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected agent dir %s to be removed, stat err=%v", dir, err)
	}
}

func TestStopOwnedAgentsCleansUpEmptySocketWhenDaemonDead(t *testing.T) {
	home := t.TempDir()
	ownerID := "outer-test-owner"
	agentID := "ax-empty-sock"
	dir := AgentDir(home, agentID)
	meta := AgentMeta{
		ID:      agentID,
		OwnerID: ownerID,
	}
	if err := WriteMeta(dir, meta); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}

	if err := StopOwnedAgents(home, ownerID); err != nil {
		t.Fatalf("StopOwnedAgents with empty socket and dead daemon: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected agent dir %s to be removed, stat err=%v", dir, err)
	}
}

func TestStopOwnedAgentsRetainsStateWhenLiveDaemonUnreachable(t *testing.T) {
	home := t.TempDir()
	ownerID := "outer-test-owner"
	agentID := "ax-live-unreachable"
	dir := AgentDir(home, agentID)
	meta := AgentMeta{
		ID:      agentID,
		OwnerID: ownerID,
		Socket:  filepath.Join(dir, "control.sock"),
	}
	if err := WriteMeta(dir, meta); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	// Use the current test process PID to simulate a live daemon whose socket is unreachable.
	if err := writeFileAtomic(filepath.Join(dir, "daemon.pid"), []byte(strconv.Itoa(os.Getpid()))); err != nil {
		t.Fatalf("write daemon.pid: %v", err)
	}

	if err := StopOwnedAgents(home, ownerID); err == nil {
		t.Fatal("expected error when live daemon has unreachable control socket, got nil")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("expected agent dir %s to be retained, stat err=%v", dir, err)
	}
}
