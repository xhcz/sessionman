package sessions

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func globCodexRollouts(root string) ([]string, error) {
	return filepath.Glob(filepath.Join(root, "*", "*", "*", "*.jsonl"))
}

func codexSessionsRoot(path string) string {
	return filepath.Join(filepath.Dir(path), "..", "..", "..")
}

// codexThreadRollouts picks a thread's pages from one listing of its sessions
// root; a page's ancestors predate it, so the listing that found the page has them.
func codexThreadRollouts(rollouts []string, threadID string) []string {
	var matches []string
	for _, path := range rollouts {
		name := filepath.Base(path)
		if strings.HasPrefix(name, "rollout-") && (strings.HasSuffix(name, "-"+threadID+".jsonl") || strings.HasSuffix(name, "_"+threadID+".jsonl")) {
			matches = append(matches, path)
		}
	}
	return matches
}

func scanCodexLines(path string, visit func([]byte) bool) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return scanCodexFile(file, visit)
}

func scanCodexFile(file *os.File, visit func([]byte) bool) error {
	active := map[string]bool{}
	stopped := false
	var rollouts []string
	var scan func(*os.File, *int64, bool) error
	scan = func(file *os.File, limit *int64, ancestor bool) error {
		path := filepath.Clean(file.Name())
		if active[path] {
			return fmt.Errorf("cyclic Codex history reference: %s", path)
		}
		active[path] = true
		defer delete(active, path)
		var source io.Reader = file
		if limit != nil {
			info, err := file.Stat()
			if err != nil {
				return err
			}
			if *limit <= 0 || *limit > info.Size() {
				return fmt.Errorf("invalid Codex history byte offset %d for %s (%d bytes)", *limit, path, info.Size())
			}
			var last [1]byte
			if _, err := file.ReadAt(last[:], *limit-1); err != nil {
				return err
			}
			if last[0] != '\n' {
				return fmt.Errorf("Codex history byte offset %d splits a record in %s", *limit, path)
			}
			source = io.LimitReader(file, *limit)
		}
		reader := bufio.NewReaderSize(source, 64*1024)
		first, err := reader.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return err
		}
		var meta struct {
			Type    string
			Payload struct {
				HistoryBase *struct {
					ThreadID      string `json:"thread_id"`
					EndByteOffset int64  `json:"end_byte_offset"`
				} `json:"history_base"`
			}
		}
		hasMeta := json.Unmarshal(first, &meta) == nil && meta.Type == "session_meta"
		if hasMeta && !ancestor {
			if visit(first) {
				stopped = true
				return nil
			}
		}
		if hasMeta && meta.Payload.HistoryBase != nil {
			base := meta.Payload.HistoryBase
			if base.ThreadID == "" || strings.ContainsAny(base.ThreadID, `/\*?[]`) {
				return fmt.Errorf("invalid Codex history thread ID %q in %s", base.ThreadID, path)
			}
			// A page's physical thread ID is its filename suffix, not the logical session ID.
			if rollouts == nil {
				var err error
				if rollouts, err = globCodexRollouts(codexSessionsRoot(path)); err != nil {
					return err
				}
			}
			matches := codexThreadRollouts(rollouts, base.ThreadID)
			if len(matches) != 1 {
				return fmt.Errorf("Codex history thread %s referenced by %s: found %d rollouts", base.ThreadID, path, len(matches))
			}
			parent, err := os.Open(matches[0])
			if err != nil {
				return err
			}
			err = scan(parent, &base.EndByteOffset, true)
			parent.Close()
			if err != nil {
				return err
			}
			if stopped {
				return nil
			}
		}
		if !hasMeta {
			if stopped = visit(first); stopped {
				return nil
			}
		}
		return scanJSONLReader(reader, func(line []byte) bool {
			stopped = visit(line)
			return stopped
		})
	}
	return scan(file, nil, false)
}

func readNativeJSONL(agent, path string) ([]map[string]any, error) {
	if agent != "codex" {
		return readJSONL(path)
	}
	var records []map[string]any
	err := scanCodexLines(path, func(line []byte) bool {
		var record map[string]any
		if json.Unmarshal(line, &record) == nil {
			records = append(records, record)
		}
		return false
	})
	return records, err
}
