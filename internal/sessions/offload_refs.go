package sessions

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xhcz/sessionman/internal/nativedirs"
)

const offloadRefScanChunkSize = 64 * 1024

type offloadSearchTarget struct {
	name  string
	bytes []byte
}

// FindReferencedFilenamesSince scans active native sessions modified at or after
// since for raw byte references to any filename in names.
//
// Missing session roots or files that disappear concurrently are ignored. Real
// I/O or database errors on active sessions return an error so callers can
// conservatively skip deleting unverified candidates.
func FindReferencedFilenamesSince(homeDir string, names []string, since time.Time) (map[string]bool, error) {
	targets, maxLen := buildOffloadSearchTargets(names)
	found := make(map[string]bool, len(targets))
	if len(targets) == 0 {
		return found, nil
	}

	for _, agent := range []string{"claude", "codex", "pi"} {
		if err := scanAgentJSONLRefs(agent, homeDir, since, targets, maxLen, found); err != nil {
			return nil, err
		}
		if len(found) == len(targets) {
			return found, nil
		}
	}

	if err := scanPiSubagentJSONLRefs(homeDir, since, targets, maxLen, found); err != nil {
		return nil, err
	}
	if len(found) == len(targets) {
		return found, nil
	}

	if err := scanAgyRefs(homeDir, since, targets, found); err != nil {
		return nil, err
	}
	return found, nil
}

func buildOffloadSearchTargets(names []string) ([]offloadSearchTarget, int) {
	seen := make(map[string]bool, len(names))
	targets := make([]offloadSearchTarget, 0, len(names))
	maxLen := 0
	for _, name := range names {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		b := []byte(name)
		if len(b) > maxLen {
			maxLen = len(b)
		}
		targets = append(targets, offloadSearchTarget{name: name, bytes: b})
	}
	return targets, maxLen
}

func sessionRootsForRefScan(agent, homeDir string) ([]string, error) {
	// Only treat a cached nativedirs error as fatal when SM_SESSION_DIR is set.
	// Under SM_CONFIG_DIR alone (SM_SESSION_DIR == ""), SessionRoots falls back
	// to native session roots even if an agent's config shadow could not resolve
	// (e.g. codex missing ~/.codex/auth.json).
	if nativedirs.FromEnv().SessionDir != "" {
		if cachedErr := nativedirs.CachedError(agent); cachedErr != nil {
			return nil, fmt.Errorf("resolve %s session roots: %w", agent, cachedErr)
		}
	}
	return uniqueCleanPaths(nativedirs.SessionRoots(agent, homeDir)), nil
}

func scanAgentJSONLRefs(agent, homeDir string, since time.Time, targets []offloadSearchTarget, maxLen int, found map[string]bool) error {
	roots, err := sessionRootsForRefScan(agent, homeDir)
	if err != nil {
		return err
	}
	for _, root := range roots {
		if _, err := os.Stat(root); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("stat %s session root %s: %w", agent, root, err)
		}
		var patterns []string
		switch agent {
		case "claude":
			patterns = []string{
				filepath.Join(root, "*", "*.jsonl"),
				filepath.Join(root, "*", "*", "subagents", "*.jsonl"),
			}
		case "codex":
			patterns = []string{filepath.Join(root, "*", "*", "*", "*.jsonl")}
		case "pi":
			patterns = []string{filepath.Join(root, "*", "*.jsonl")}
		}
		for _, pattern := range patterns {
			paths, err := filepath.Glob(pattern)
			if err != nil {
				return fmt.Errorf("glob %s sessions %s: %w", agent, pattern, err)
			}
			for _, path := range paths {
				info, err := os.Stat(path)
				if err != nil {
					if errors.Is(err, os.ErrNotExist) {
						continue
					}
					return fmt.Errorf("stat %s session %s: %w", agent, path, err)
				}
				if !info.Mode().IsRegular() || info.ModTime().Before(since) {
					continue
				}
				if err := scanFileForTargets(path, targets, maxLen, found); err != nil {
					return fmt.Errorf("scan %s session %s: %w", agent, path, err)
				}
				if len(found) == len(targets) {
					return nil
				}
			}
		}
	}
	return nil
}

func scanPiSubagentJSONLRefs(homeDir string, since time.Time, targets []offloadSearchTarget, maxLen int, found map[string]bool) error {
	if homeDir == "" {
		return nil
	}
	root := filepath.Join(homeDir, ".local", "state", "sessionman", "subagents")
	if _, err := os.Stat(root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat pi subagent session root %s: %w", root, err)
	}
	pattern := filepath.Join(root, "*", "*.jsonl")
	paths, err := filepath.Glob(pattern)
	if err != nil {
		return fmt.Errorf("glob pi subagent sessions %s: %w", pattern, err)
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("stat pi subagent session %s: %w", path, err)
		}
		if !info.Mode().IsRegular() || info.ModTime().Before(since) {
			continue
		}
		if err := scanFileForTargets(path, targets, maxLen, found); err != nil {
			return fmt.Errorf("scan pi subagent session %s: %w", path, err)
		}
		if len(found) == len(targets) {
			return nil
		}
	}
	return nil
}

func scanAgyRefs(homeDir string, since time.Time, targets []offloadSearchTarget, found map[string]bool) error {
	roots, err := sessionRootsForRefScan("agy", homeDir)
	if err != nil {
		return err
	}
	for _, root := range roots {
		convDir := filepath.Join(root, "conversations")
		if _, err := os.Stat(convDir); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("stat agy conversations dir %s: %w", convDir, err)
		}
		paths, err := filepath.Glob(filepath.Join(convDir, "*.db"))
		if err != nil {
			return fmt.Errorf("glob agy sessions in %s: %w", convDir, err)
		}
		for _, dbPath := range paths {
			info, err := os.Stat(dbPath)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return fmt.Errorf("stat agy session %s: %w", dbPath, err)
			}
			if !info.Mode().IsRegular() {
				continue
			}
			latestMod := info.ModTime()
			if walInfo, walErr := os.Stat(dbPath + "-wal"); walErr == nil {
				if walInfo.ModTime().After(latestMod) {
					latestMod = walInfo.ModTime()
				}
			} else if !errors.Is(walErr, os.ErrNotExist) {
				return fmt.Errorf("stat agy wal %s: %w", dbPath+"-wal", walErr)
			}
			if latestMod.Before(since) {
				continue
			}
			if err := scanAgyDBForTargets(dbPath, targets, found); err != nil {
				return fmt.Errorf("scan agy session %s: %w", dbPath, err)
			}
			if len(found) == len(targets) {
				return nil
			}
		}
	}
	return nil
}

func scanAgyDBForTargets(dbPath string, targets []offloadSearchTarget, found map[string]bool) error {
	db, err := agyOpen(dbPath, true)
	if err != nil {
		if _, statErr := os.Stat(dbPath); errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer db.Close()

	allOffloadPrefix := true
	for _, t := range targets {
		if !found[t.name] && !strings.HasPrefix(t.name, "offload-") {
			allOffloadPrefix = false
			break
		}
	}

	var rows *sql.Rows
	if allOffloadPrefix {
		rows, err = db.Query(`SELECT step_payload FROM steps WHERE instr(step_payload, ?) > 0`, []byte("offload-"))
	} else {
		rows, err = db.Query(`SELECT step_payload FROM steps`)
	}
	if err != nil {
		if _, statErr := os.Stat(dbPath); errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return err
		}
		if len(payload) == 0 {
			continue
		}
		for _, t := range targets {
			if found[t.name] {
				continue
			}
			if bytes.Contains(payload, t.bytes) {
				found[t.name] = true
				if len(found) == len(targets) {
					return nil
				}
			}
		}
	}
	return rows.Err()
}

func scanFileForTargets(path string, targets []offloadSearchTarget, maxLen int, found map[string]bool) error {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer file.Close()

	overlap := max(0, maxLen-1)
	buf := make([]byte, overlap+offloadRefScanChunkSize)
	carry := 0

	for {
		n, readErr := file.Read(buf[carry : carry+offloadRefScanChunkSize])
		if n > 0 {
			window := buf[:carry+n]
			for _, t := range targets {
				if found[t.name] {
					continue
				}
				if bytes.Contains(window, t.bytes) {
					found[t.name] = true
					if len(found) == len(targets) {
						return nil
					}
				}
			}
			if overlap > 0 {
				if len(window) >= overlap {
					copy(buf[:overlap], window[len(window)-overlap:])
					carry = overlap
				} else {
					carry = len(window)
				}
			}
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

func uniqueCleanPaths(paths []string) []string {
	seen := make(map[string]bool, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" {
			continue
		}
		cleaned := filepath.Clean(p)
		if seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		out = append(out, cleaned)
	}
	return out
}
