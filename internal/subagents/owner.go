package subagents

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

func leaseTTL() time.Duration {
	if ttl, err := time.ParseDuration(os.Getenv("SM_SUBAGENT_OWNER_LEASE_TTL")); err == nil && ttl > 0 {
		return ttl
	}
	return 2 * time.Minute
}

// Use the same open file for freshness and identity, including across atomic replacement.
func readLease(path string, ttl time.Duration) (string, error) {
	f, err := openLease(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || time.Since(info.ModTime()) > ttl {
		return "", fmt.Errorf("invalid or expired owner lease %s", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return "", fmt.Errorf("missing lease instance ID in %s", path)
	}
	if len(data) > 4096 {
		return "", fmt.Errorf("lease instance ID too long in %s", path)
	}
	return string(data), nil
}

func (m *AgentMeta) bindLease() error {
	path := os.Getenv("SM_SUBAGENT_OWNER_LEASE")
	if path == "" {
		return nil
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	id, err := readLease(absolute, leaseTTL())
	if err != nil {
		return err
	}
	m.OwnerLease, m.OwnerLeaseID = absolute, id
	return nil
}

func (m *AgentMeta) checkLease(ttl time.Duration) error {
	if m.OwnerLease == "" {
		return nil
	}
	id, err := readLease(m.OwnerLease, ttl)
	if err != nil {
		return err
	}
	if id != m.OwnerLeaseID {
		return fmt.Errorf("owner lease %s was replaced", m.OwnerLease)
	}
	return nil
}

// Closing the descriptor releases the OS lock even after an abnormal daemon exit.
// Never unlink the lock file: a second opener must always contend on the same inode.
func lockDaemon(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	locked, err := tryDaemonLock(f)
	if err != nil || !locked {
		f.Close()
		return nil, err
	}
	return f, nil
}
