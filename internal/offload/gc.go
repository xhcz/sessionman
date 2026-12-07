package offload

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/sessions"
)

const gcScanChunkSize = 64 * 1024

type gcCandidate struct {
	name  string
	path  string
	bytes []byte
}

func GCHistoryFiles(homeDir, keepPath string, now time.Time, retention time.Duration) error {
	// Offload history lives in a global directory shared with native sessions under
	// homeDir. Under SM_SESSION_DIR isolation, nativedirs.SessionRoots hides native
	// sessions under homeDir, so skip GC rather than risk deleting files still
	// referenced by uninspected native sessions.
	if nativedirs.FromEnv().SessionDir != "" {
		return nil
	}

	historyDir := HistoryDir(homeDir)
	entries, err := os.ReadDir(historyDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read offload history directory %s: %w", historyDir, err)
	}

	var keepClean, keepBase string
	if keepPath != "" {
		keepClean = filepath.Clean(keepPath)
		keepBase = filepath.Base(keepClean)
	}

	var candidates []gcCandidate
	var liveOffloadPaths []string
	maxTargetLen := 0

	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		name := entry.Name()
		if !IsHistoryFilename(name) {
			continue
		}
		fullPath := filepath.Join(historyDir, name)
		cleanFull := filepath.Clean(fullPath)
		if keepPath != "" && (cleanFull == keepClean || name == keepBase) {
			liveOffloadPaths = append(liveOffloadPaths, fullPath)
			continue
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("stat offload file %s: %w", fullPath, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if now.Sub(info.ModTime()) > retention {
			b := []byte(name)
			if len(b) > maxTargetLen {
				maxTargetLen = len(b)
			}
			candidates = append(candidates, gcCandidate{
				name:  name,
				path:  fullPath,
				bytes: b,
			})
		} else {
			liveOffloadPaths = append(liveOffloadPaths, fullPath)
		}
	}

	// Fast path: nothing expired, avoid all session and file I/O.
	if len(candidates) == 0 {
		return nil
	}

	referenced := make(map[string]bool, len(candidates))

	// 1. Protect expired offloads referenced by non-expired offload files.
	for _, livePath := range liveOffloadPaths {
		if err := scanOffloadFileForCandidates(livePath, candidates, maxTargetLen, referenced); err != nil {
			return fmt.Errorf("scan offload file %s: %w", livePath, err)
		}
		if len(referenced) == len(candidates) {
			return nil
		}
	}

	// 2. Protect expired offloads referenced by recent native sessions.
	remaining := make([]string, 0, len(candidates)-len(referenced))
	for _, c := range candidates {
		if !referenced[c.name] {
			remaining = append(remaining, c.name)
		}
	}
	if len(remaining) > 0 {
		since := now.Add(-retention)
		sessionRefs, err := sessions.FindReferencedFilenamesSince(homeDir, remaining, since)
		if err != nil {
			return fmt.Errorf("scan active sessions for offload references: %w", err)
		}
		for name := range sessionRefs {
			referenced[name] = true
		}
	}

	// 3. Protect transitive chains: if a preserved expired offload references
	// another expired offload, preserve that one too.
	scannedExpired := make(map[string]bool, len(candidates))
	for len(referenced) < len(candidates) {
		progressed := false
		for _, c := range candidates {
			if !referenced[c.name] || scannedExpired[c.name] {
				continue
			}
			scannedExpired[c.name] = true
			before := len(referenced)
			if err := scanOffloadFileForCandidates(c.path, candidates, maxTargetLen, referenced); err != nil {
				return fmt.Errorf("scan referenced offload file %s: %w", c.path, err)
			}
			if len(referenced) > before {
				progressed = true
			}
		}
		if !progressed {
			break
		}
	}

	// 4. Delete only expired candidates with no active references.
	var removeErrs []error
	for _, c := range candidates {
		if referenced[c.name] {
			continue
		}
		if err := os.Remove(c.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			removeErrs = append(removeErrs, fmt.Errorf("remove expired offload file %s: %w", c.path, err))
		}
	}
	return errors.Join(removeErrs...)
}

func scanOffloadFileForCandidates(path string, candidates []gcCandidate, maxTargetLen int, found map[string]bool) error {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer file.Close()

	overlap := max(0, maxTargetLen-1)
	buf := make([]byte, overlap+gcScanChunkSize)
	carry := 0

	for {
		n, readErr := file.Read(buf[carry : carry+gcScanChunkSize])
		if n > 0 {
			window := buf[:carry+n]
			for _, c := range candidates {
				if found[c.name] {
					continue
				}
				if bytes.Contains(window, c.bytes) {
					found[c.name] = true
					if len(found) == len(candidates) {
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
