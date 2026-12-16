package subagents

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/xhcz/sessionman/internal/presets"
)

// AgentMeta is the durable identity of one ExternalSubagent, written by the thin shell at Start
// and updated by its daemon (native session, socket). It is the cold-resume source of truth.
type AgentMeta struct {
	FirstTurnPending    bool           `json:"first_turn_pending,omitempty"`
	ID                  string         `json:"id"`
	Name                string         `json:"name,omitempty"`
	Preset              presets.Preset `json:"preset"`
	TimeoutSeconds      int64          `json:"timeout_seconds,omitempty"`
	Mode                string         `json:"mode"`
	Cwd                 string         `json:"cwd"`
	Session             string         `json:"session,omitempty"`
	NativeID            string         `json:"native_id,omitempty"`
	Worktree            *Worktree      `json:"worktree,omitempty"`
	ConnectionID        string         `json:"connection_id"`
	OwnerID             string         `json:"owner_id"`
	OwnerLease          string         `json:"owner_lease,omitempty"`
	OwnerLeaseID        string         `json:"owner_lease_id,omitempty"`
	OwnerPID            int            `json:"owner_pid"`
	DelegationDepth     int            `json:"delegation_depth"`
	AxBinary            string         `json:"ax_binary,omitempty"`
	Socket              string         `json:"socket"`
	Created             string         `json:"created"`
	ContextTokens       int            `json:"context_tokens,omitempty"`
	ContextNotifiedStep int            `json:"context_milestone_step,omitempty"`
}

// AgentDir is the daemon state directory of one ExternalSubagent. Note that
// .local/state/sessionman/subagents/<id> already holds Pi session files; the two are never mixed.
func AgentDir(home, id string) string {
	return filepath.Join(home, ".local", "state", "sessionman", "agents", id)
}

func OwnedAgents(home, ownerID string) []AgentMeta {
	entries, _ := os.ReadDir(filepath.Join(home, ".local", "state", "sessionman", "agents"))
	var agents []AgentMeta
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		meta, err := ReadMeta(AgentDir(home, entry.Name()))
		if err == nil && meta.OwnerID == ownerID {
			agents = append(agents, meta)
		}
	}
	return agents
}

func StopOwnedAgents(home, ownerID string) error {
	var first error
	for _, meta := range OwnedAgents(home, ownerID) {
		dir := AgentDir(home, meta.ID)
		if err := stopOwnedAgent(dir, meta); err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		if err := os.RemoveAll(dir); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func stopOwnedAgent(dir string, meta AgentMeta) error {
	if meta.Socket == "" {
		if !daemonAlive(dir) {
			return nil
		}
		return fmt.Errorf("ExternalSubagent %s has no control socket; state retained", meta.ID)
	}
	if _, err := controlCall(meta.Socket, controlRequest{Op: "stop"}); err != nil {
		if !daemonAlive(dir) {
			_ = os.Remove(meta.Socket)
			return nil
		}
		return fmt.Errorf("stop ExternalSubagent %s: %w; state retained", meta.ID, err)
	}
	return nil
}

func daemonAlive(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "daemon.pid"))
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return false
	}
	return pidAlive(pid)
}

func metaPath(dir string) string { return filepath.Join(dir, "meta.json") }

func ReadMeta(dir string) (AgentMeta, error) {
	var meta AgentMeta
	data, err := os.ReadFile(metaPath(dir))
	if err != nil {
		return meta, err
	}
	stored := struct {
		*AgentMeta
		ContextMilestoneStep      *int `json:"context_milestone_step"`
		LegacyContextNotifiedStep int  `json:"context_notified_step"`
	}{AgentMeta: &meta}
	if err := json.Unmarshal(data, &stored); err != nil {
		return meta, fmt.Errorf("invalid agent meta %s: %w", metaPath(dir), err)
	}
	if stored.ContextMilestoneStep != nil {
		meta.ContextNotifiedStep = *stored.ContextMilestoneStep
	} else {
		// The legacy watermark started at 100% (step 1) and advanced every 20%.
		switch {
		case stored.LegacyContextNotifiedStep >= 46: // 1000%
			meta.ContextNotifiedStep = 3
		case stored.LegacyContextNotifiedStep >= 11: // 300%
			meta.ContextNotifiedStep = 2
		case stored.LegacyContextNotifiedStep >= 2: // 120%
			meta.ContextNotifiedStep = 1
		}
	}
	return meta, nil
}

func WriteMeta(dir string, meta AgentMeta) error {
	if meta.Created == "" {
		meta.Created = time.Now().UTC().Format(time.RFC3339Nano)
	}
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return writeFileAtomic(metaPath(dir), data)
}

// socketPath picks the control socket location; macOS rejects sockaddr paths over ~104 bytes,
// so long homes (smoke mkdtemp) fall back to a short path under the temp dir.
func socketPath(dir, id string) string {
	path := filepath.Join(dir, "control.sock")
	if len(path) <= 100 {
		return path
	}
	short := id
	if len(short) > 11 {
		short = short[len(short)-8:]
	}
	return filepath.Join(os.TempDir(), "ax-"+short+".sock")
}

func validateSocketPath(path string) error {
	if path == "" || len(path) > 100 {
		return fmt.Errorf("invalid control socket path (%d bytes): %s", len(path), path)
	}
	return nil
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}
