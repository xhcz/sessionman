package sessions

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// recentPlan lets discovery finish, in the same read, the home-list summary of
// every session that can still rank among the displayed ones, so no session
// file is opened twice during interactive startup.
type recentPlan struct {
	workspace        string
	limit            int
	includeSubagents bool
	pinnedAgent      string
	pinnedID         string
	mu               sync.Mutex
	ranked           map[recentBucket]map[string]Summary
}

type recentBucket struct {
	agent   string
	current bool
}

func rankedBefore(a, b Summary) bool {
	if a.UpdatedAt != b.UpdatedAt {
		return a.UpdatedAt > b.UpdatedAt
	}
	if a.ID != b.ID {
		return a.ID < b.ID
	}
	return a.Source < b.Source
}

// admit reports whether item can still be displayed. Only settled items count
// against later ones, so the admitted set always contains the displayed set.
func (p *recentPlan) admit(item Summary, settled bool) bool {
	if p == nil {
		return false
	}
	if item.Agent == p.pinnedAgent && item.ID == p.pinnedID {
		return true
	}
	if item.IsSubagent && !p.includeSubagents {
		return false
	}
	bucket := recentBucket{item.Agent, matchesWorkspaceSummary(item, p.workspace)}
	p.mu.Lock()
	defer p.mu.Unlock()
	ahead := 0
	for id, other := range p.ranked[bucket] {
		if id != item.ID && rankedBefore(other, item) {
			ahead++
		}
	}
	if ahead >= p.limit {
		return false
	}
	if settled {
		if p.ranked == nil {
			p.ranked = map[recentBucket]map[string]Summary{}
		}
		if p.ranked[bucket] == nil {
			p.ranked[bucket] = map[string]Summary{}
		}
		if previous, ok := p.ranked[bucket][item.ID]; !ok || rankedBefore(item, previous) {
			p.ranked[bucket][item.ID] = item
		}
	}
	return true
}

type userEvent struct {
	end  int64
	text string
}

type codexBase struct {
	ThreadID      string `json:"thread_id"`
	EndByteOffset int64  `json:"end_byte_offset"`
}

// jsonlFile is the single forward read of one session file: its own metadata
// and the user messages read, kept for history composition and summaries.
type jsonlFile struct {
	item     Summary
	events   []userEvent
	lineEnds []int64
	// tailEnds are the record ends in the tail read for the timestamp, which
	// may lie beyond an early stop.
	tailStart int64
	tailEnds  []int64
	scanned   int64
	complete  bool
	size      int64
	base      *codexBase
	wanted    bool
	err       error
}

// suffixReader keeps the tail bytes read backwards for the timestamp so the
// forward read takes them from memory instead of reading them again.
type suffixReader struct {
	file  io.ReaderAt
	start int64
	data  []byte
}

func (r *suffixReader) ReadAt(p []byte, offset int64) (int, error) {
	n, err := r.file.ReadAt(p, offset)
	if n > 0 && offset+int64(n) == r.start {
		r.data = append(p[:n:n], r.data...)
		r.start = offset
	}
	return n, err
}

func readJSONLFile(agent, path string, plan *recentPlan, full bool) jsonlFile {
	scan := jsonlFile{item: Summary{Agent: agent, Source: path}}
	file, err := os.Open(path)
	if err != nil {
		scan.err = err
		return scan
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		scan.err = err
		return scan
	}
	scan.size = info.Size()
	tail := &suffixReader{file: file, start: info.Size()}
	scan.item.UpdatedAt = sessionFileTimestamp(tail, info)
	if agent == "codex" {
		scan.tailStart = tail.start
		for i, b := range tail.data {
			if b == '\n' {
				scan.tailEnds = append(scan.tailEnds, tail.start+int64(i)+1)
			}
		}
	}
	scan.wanted = full
	reader := bufio.NewReaderSize(io.MultiReader(io.NewSectionReader(file, 0, tail.start), bytes.NewReader(tail.data)), 64*1024)
	decode := jsonlRecordDecoder(agent)
	item := &scan.item
	head, preview := true, false
	for {
		line, readErr := reader.ReadBytes('\n')
		if readErr != nil && readErr != io.EOF {
			scan.err = readErr
			return scan
		}
		first := scan.scanned == 0
		scan.scanned += int64(len(line))
		if agent == "codex" && len(line) > 0 && line[len(line)-1] == '\n' {
			scan.lineEnds = append(scan.lineEnds, scan.scanned)
		}
		var user bool
		var record map[string]any
		if head {
			user, record = readJSONLHead(agent, line, item)
			if first && agent == "codex" {
				scan.base = codexHistoryBase(line)
			}
		} else {
			user = jsonlUserLine(agent, line)
		}
		if user {
			if record == nil && json.Unmarshal(line, &record) != nil {
				record = nil
			}
			if record != nil {
				for _, message := range decode(record).Messages {
					if message.Role != "user" {
						continue
					}
					text := TextContent(message.Content)
					scan.events = append(scan.events, userEvent{end: scan.scanned, text: text})
					preview = preview || isSessionPreview(text)
				}
			}
		}
		if readErr == io.EOF {
			scan.complete = true
			return scan
		}
		if head && item.ID != "" && item.Workspace != "" && preview {
			head = false
			if !full {
				probe := *item
				settled := scan.base == nil
				if settled {
					replayUserMessages(&probe, scan.events, true)
				}
				full = plan.admit(probe, settled)
			}
			if !full {
				return scan
			}
			scan.wanted = true
		}
	}
}

// readJSONLHead applies one record to the session metadata and reports whether
// it is a user record, decoding the line once.
func readJSONLHead(agent string, line []byte, item *Summary) (bool, map[string]any) {
	if agent == "codex" {
		var envelope struct {
			Type    string
			Payload struct {
				Type, Role, ID, Cwd string
				SessionID           string `json:"session_id"`
				Timestamp, Source   any
			}
		}
		if json.Unmarshal(line, &envelope) != nil {
			return false, nil
		}
		payload := envelope.Payload
		if envelope.Type == "session_meta" && item.ID == "" {
			item.ID = firstNonEmpty(payload.ID, payload.SessionID)
			item.Workspace = payload.Cwd
			item.StartedAt = timeValue(payload.Timestamp)
			item.IsSubagent = codexSubagentSource(payload.Source)
		}
		return envelope.Type == "response_item" && payload.Type == "message" && payload.Role == "user", nil
	}
	var record map[string]any
	if json.Unmarshal(line, &record) != nil {
		return false, nil
	}
	switch agent {
	case "claude":
		if sidechain, _ := record["isSidechain"].(bool); sidechain {
			item.IsSubagent = true
			if agentID := stringValue(record["agentId"]); agentID != "" {
				item.ID = agentID
			}
		}
		if item.StartedAt == "" {
			item.StartedAt = timeValue(record["timestamp"])
		}
		if item.ID == "" {
			item.ID = stringValue(record["sessionId"])
		}
		if item.Workspace == "" {
			item.Workspace = stringValue(record["cwd"])
		}
	case "pi":
		if stringValue(record["type"]) == "session" {
			item.ID = stringValue(record["id"])
			item.Workspace = stringValue(record["cwd"])
			item.StartedAt = timeValue(record["timestamp"])
		}
	}
	return jsonlUserRecord(agent, record), record
}

func jsonlUserLine(agent string, line []byte) bool {
	switch agent {
	case "claude":
		var envelope struct{ Type string }
		return json.Unmarshal(line, &envelope) == nil && envelope.Type == "user"
	case "codex":
		var envelope struct {
			Type    string
			Payload struct{ Type, Role string }
		}
		return json.Unmarshal(line, &envelope) == nil && envelope.Type == "response_item" && envelope.Payload.Type == "message" && envelope.Payload.Role == "user"
	case "pi":
		var envelope struct {
			Type    string
			Message struct{ Role string }
		}
		return json.Unmarshal(line, &envelope) == nil && envelope.Type == "message" && envelope.Message.Role == "user"
	}
	return false
}

func codexHistoryBase(line []byte) *codexBase {
	var meta struct {
		Type    string
		Payload struct {
			HistoryBase *codexBase `json:"history_base"`
		}
	}
	if json.Unmarshal(line, &meta) != nil || meta.Type != "session_meta" {
		return nil
	}
	return meta.Payload.HistoryBase
}

func replayUserMessages(item *Summary, events []userEvent, untilTitle bool) {
	for _, event := range events {
		item.addUserMessage(event.text)
		if item.Title == "" && isSessionPreview(event.text) {
			item.Title = oneLine(event.text, 96)
		}
		if untilTitle && item.Title != "" {
			return
		}
	}
}

func discoverJSONL(agent string, plan *recentPlan, patterns ...string) ([]Summary, error) {
	var items []Summary
	var failures []error
	for _, pattern := range patterns {
		paths, err := filepath.Glob(pattern)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		scans := readJSONLFiles(agent, paths, plan, nil)
		for i := range scans {
			if scans[i].err != nil {
				failures = append(failures, scans[i].err)
				continue
			}
			if item, ok := summarizeScan(scans[i], nil, true, plan); ok {
				items = append(items, item)
			}
		}
	}
	return items, errors.Join(failures...)
}

func summarizeScan(scan jsonlFile, inherited []userEvent, inheritedComplete bool, plan *recentPlan) (Summary, bool) {
	item := scan.item
	summarized := plan != nil && scan.complete && inheritedComplete
	item.collectUserPrompts = summarized
	item.summarized = summarized
	replayUserMessages(&item, append(inherited, scan.events...), !summarized)
	return item, item.ID != ""
}

// readJSONLFiles reads every path once with four workers. A group's files are
// read in order by one worker so a page knows, before it is read, whether a
// newer page needs its whole history.
func readJSONLFiles(agent string, paths []string, plan *recentPlan, groups [][]int) []jsonlFile {
	scans := make([]jsonlFile, len(paths))
	if groups == nil {
		groups = make([][]int, len(paths))
		for i := range paths {
			groups[i] = []int{i}
		}
	}
	if plan != nil {
		// Newest first, so the sessions that end up displayed are usually
		// admitted before older ones, which then stop after their metadata.
		modified := make([]int64, len(paths))
		for i, path := range paths {
			if info, err := os.Stat(path); err == nil {
				modified[i] = info.ModTime().UnixNano()
			}
		}
		newest := func(group []int) int64 {
			var latest int64
			for _, i := range group {
				latest = max(latest, modified[i])
			}
			return latest
		}
		sort.SliceStable(groups, func(i, j int) bool { return newest(groups[i]) > newest(groups[j]) })
	}
	jobs := make(chan []int)
	var workers sync.WaitGroup
	for range min(4, len(groups)) {
		workers.Go(func() {
			for group := range jobs {
				needed := map[string]bool{}
				for _, i := range group {
					scans[i] = readJSONLFile(agent, paths[i], plan, needed[filepath.Clean(paths[i])])
					if scans[i].complete && scans[i].base != nil {
						if matches := codexThreadRollouts(paths, scans[i].base.ThreadID); len(matches) == 1 {
							needed[filepath.Clean(matches[0])] = true
						}
					}
				}
			}
		})
	}
	for _, group := range groups {
		jobs <- group
	}
	close(jobs)
	workers.Wait()
	return scans
}

// splitsRecord reports whether limit falls inside a record, judged only from
// bytes this read saw.
func (f *jsonlFile) splitsRecord(limit int64) bool {
	ends := f.lineEnds
	if limit > f.scanned {
		if limit <= f.tailStart {
			return false
		}
		ends = f.tailEnds
	}
	index := sort.Search(len(ends), func(i int) bool { return ends[i] >= limit })
	return index == len(ends) || ends[index] != limit
}

func readJSONLMetadata(agent, path string) (Summary, bool, error) {
	scan := readJSONLFile(agent, path, nil, false)
	if scan.err != nil {
		return scan.item, false, scan.err
	}
	var inherited []userEvent
	if agent == "codex" && scan.base != nil {
		rollouts, err := globCodexRollouts(codexSessionsRoot(path))
		if err != nil {
			return scan.item, false, err
		}
		history := codexHistory{rollouts: rollouts, scans: map[string]*jsonlFile{}}
		if inherited, _, err = history.inherited(path, scan.base, false, map[string]bool{filepath.Clean(path): true}); err != nil {
			return scan.item, false, err
		}
	}
	item, ok := summarizeScan(scan, inherited, false, nil)
	return item, ok, nil
}
