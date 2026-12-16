package subagents

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestReadMetaMigratesLegacyContextWatermark(t *testing.T) {
	for _, tc := range []struct {
		legacy int
		want   int
	}{
		{1, 0},  // 100%
		{2, 1},  // 120%
		{10, 1}, // 280%
		{11, 2}, // 300%
		{45, 2}, // 980%
		{46, 3}, // 1000%
		{71, 3}, // 1500%
	} {
		t.Run(strconv.Itoa(tc.legacy), func(t *testing.T) {
			dir := t.TempDir()
			data := []byte(`{"context_notified_step":` + strconv.Itoa(tc.legacy) + `}`)
			if err := os.WriteFile(metaPath(dir), data, 0600); err != nil {
				t.Fatal(err)
			}
			meta, err := ReadMeta(dir)
			if err != nil {
				t.Fatal(err)
			}
			if meta.ContextNotifiedStep != tc.want {
				t.Fatalf("migrated step = %d, want %d", meta.ContextNotifiedStep, tc.want)
			}
			if err := WriteMeta(dir, meta); err != nil {
				t.Fatal(err)
			}
			meta, err = ReadMeta(dir)
			if err != nil {
				t.Fatal(err)
			}
			if meta.ContextNotifiedStep != tc.want {
				t.Fatalf("reloaded step = %d, want %d", meta.ContextNotifiedStep, tc.want)
			}
		})
	}
}

func TestReadMetaPrefersExplicitMilestoneFieldOverLegacy(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want int
	}{
		{
			name: "explicit zero overrides legacy",
			raw:  `{"context_milestone_step":0,"context_notified_step":46}`,
			want: 0,
		},
		{
			name: "explicit nonzero overrides legacy",
			raw:  `{"context_milestone_step":1,"context_notified_step":46}`,
			want: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(metaPath(dir), []byte(tc.raw), 0600); err != nil {
				t.Fatal(err)
			}
			meta, err := ReadMeta(dir)
			if err != nil {
				t.Fatal(err)
			}
			if meta.ContextNotifiedStep != tc.want {
				t.Fatalf("step = %d, want %d", meta.ContextNotifiedStep, tc.want)
			}
		})
	}
}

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
