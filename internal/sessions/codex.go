package sessions

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

func discoverCodexIn(root string, _ bool, plan *recentPlan) ([]Summary, error) {
	return discoverCodexRollouts(root, plan)
}

func discoverCodexRollouts(root string, plan *recentPlan) ([]Summary, error) {
	paths, err := globCodexRollouts(root)
	if err != nil {
		return nil, err
	}
	// Pages of one paginated session share the logical ID in their file names.
	byLogical := map[string]int{}
	var groups [][]int
	order := make([]int, len(paths))
	for i := range paths {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return filepath.Base(paths[order[a]]) > filepath.Base(paths[order[b]]) })
	for _, i := range order {
		logical := codexLogicalID(filepath.Base(paths[i]))
		group, ok := byLogical[logical]
		if !ok || logical == "" {
			group = len(groups)
			byLogical[logical] = group
			groups = append(groups, nil)
		}
		groups[group] = append(groups[group], i)
	}
	scans := readJSONLFiles("codex", paths, plan, groups)
	history := codexHistory{rollouts: paths, scans: make(map[string]*jsonlFile, len(paths))}
	for i := range scans {
		history.scans[filepath.Clean(paths[i])] = &scans[i]
	}
	type page struct {
		scan      jsonlFile
		inherited []userEvent
		complete  bool
	}
	best := map[string]page{}
	var failures []error
	for i := range scans {
		scan := scans[i]
		if scan.err != nil {
			failures = append(failures, scan.err)
			continue
		}
		inherited, complete, err := history.inherited(paths[i], scan.base, scan.wanted && scan.complete, map[string]bool{filepath.Clean(paths[i]): true})
		if err != nil {
			failures = append(failures, err)
			continue
		}
		item := scan.item
		if item.ID == "" {
			continue
		}
		previous, ok := best[item.ID]
		if !ok || item.UpdatedAt > previous.scan.item.UpdatedAt ||
			(item.UpdatedAt == previous.scan.item.UpdatedAt && item.Source > previous.scan.item.Source) {
			best[item.ID] = page{scan, inherited, complete}
		}
	}
	items := make([]Summary, 0, len(best))
	for _, page := range best {
		item, _ := summarizeScan(page.scan, page.inherited, page.complete, plan)
		items = append(items, item)
	}
	return items, errors.Join(failures...)
}

func codexLogicalID(name string) string {
	const prefix = len("rollout-2006-01-02T15-04-05-")
	if !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, ".jsonl") || len(name) <= prefix+len(".jsonl") {
		return ""
	}
	logical, _, _ := strings.Cut(strings.TrimSuffix(name[prefix:], ".jsonl"), "_")
	return logical
}

// codexHistory composes a page's inherited user messages from the pass's own
// reads of its ancestor pages instead of reading those pages again.
type codexHistory struct {
	rollouts []string
	scans    map[string]*jsonlFile
}

func (h codexHistory) inherited(path string, base *codexBase, full bool, active map[string]bool) ([]userEvent, bool, error) {
	if base == nil {
		return nil, true, nil
	}
	if base.ThreadID == "" || strings.ContainsAny(base.ThreadID, `/\*?[]`) {
		return nil, false, fmt.Errorf("invalid Codex history thread ID %q in %s", base.ThreadID, path)
	}
	// A page's physical thread ID is its filename suffix, not the logical session ID.
	matches := codexThreadRollouts(h.rollouts, base.ThreadID)
	if len(matches) != 1 {
		return nil, false, fmt.Errorf("Codex history thread %s referenced by %s: found %d rollouts", base.ThreadID, path, len(matches))
	}
	parentPath := filepath.Clean(matches[0])
	if active[parentPath] {
		return nil, false, fmt.Errorf("cyclic Codex history reference: %s", parentPath)
	}
	active[parentPath] = true
	defer delete(active, parentPath)
	limit := base.EndByteOffset
	parent := h.scans[parentPath]
	if parent == nil || parent.err == nil && full && !parent.complete && parent.scanned < limit {
		// Only reached when the pass did not already read this ancestor far enough.
		scan := readJSONLFile("codex", parentPath, nil, full)
		parent = &scan
		h.scans[parentPath] = parent
	}
	if parent.err != nil {
		return nil, false, parent.err
	}
	if limit <= 0 || limit > parent.size {
		return nil, false, fmt.Errorf("invalid Codex history byte offset %d for %s (%d bytes)", limit, parentPath, parent.size)
	}
	if parent.splitsRecord(limit) {
		return nil, false, fmt.Errorf("Codex history byte offset %d splits a record in %s", limit, parentPath)
	}
	events, complete, err := h.inherited(parentPath, parent.base, full, active)
	if err != nil {
		return nil, false, err
	}
	for _, event := range parent.events {
		if event.end <= limit {
			events = append(events, event)
		}
	}
	return events, complete && (parent.complete || limit <= parent.scanned), nil
}

func parseCodex(path string, records []map[string]any) (Session, bool) {
	detail := newDetail("codex", path)
	// Track function_call names by call_id for tool result messages
	callNames := map[string]string{}
	var lastID string
	for _, record := range records {
		kind := stringValue(record["type"])
		payload, _ := record["payload"].(map[string]any)
		if kind == "session_meta" {
			if detail.ID == "" {
				detail.ID = firstNonEmpty(stringValue(payload["id"]), stringValue(payload["session_id"]))
				detail.Workspace = stringValue(payload["cwd"])
				detail.StartedAt = timeValue(payload["timestamp"])
				detail.IsSubagent = codexSubagentSource(payload["source"])
			}
			continue
		}
		if kind != "response_item" {
			continue
		}
		ts := timeValue(record["timestamp"])
		payloadType := stringValue(payload["type"])

		if payloadType == "function_call" || payloadType == "custom_tool_call" {
			callID := stringValue(payload["call_id"])
			name := stringValue(payload["name"])
			callNames[callID] = name
			rawInput := stringValue(payload["arguments"])
			if payloadType == "custom_tool_call" {
				rawInput = stringValue(payload["input"])
			}
			var input any
			if rawInput != "" {
				var parsed map[string]any
				if json.Unmarshal([]byte(rawInput), &parsed) == nil && parsed != nil {
					input = parsed
				} else {
					input = map[string]any{"raw": rawInput}
				}
			}
			block := ContentBlock{Type: "tool_use", ID: callID, Name: name, Input: input}
			// Append to last assistant message if possible
			if n := len(detail.Messages); n > 0 && detail.Messages[n-1].Role == "assistant" {
				detail.Messages[n-1].Content = append(detail.Messages[n-1].Content, block)
			} else {
				msgID := fmt.Sprintf("codex-%d", len(detail.Messages))
				detail.Messages = append(detail.Messages, Message{
					ID: msgID, ParentID: lastID, Role: "assistant",
					Content: []ContentBlock{block}, Timestamp: ts,
				})
				updateTimeBounds(&detail, ts)
				lastID = msgID
			}
			continue
		}

		if payloadType == "reasoning" {
			var summary []string
			if items, ok := payload["summary"].([]any); ok {
				for _, item := range items {
					if obj, ok := item.(map[string]any); ok {
						if text := stringValue(obj["text"]); text != "" {
							summary = append(summary, text)
						}
					}
				}
			}
			block := ContentBlock{Type: "thinking", Text: strings.Join(summary, "\n"), Signature: stringValue(payload["encrypted_content"]), ID: stringValue(payload["id"])}
			if n := len(detail.Messages); n > 0 && detail.Messages[n-1].Role == "assistant" {
				detail.Messages[n-1].Content = append(detail.Messages[n-1].Content, block)
			} else {
				msgID := fmt.Sprintf("codex-%d", len(detail.Messages))
				detail.Messages = append(detail.Messages, Message{
					ID: msgID, ParentID: lastID, Role: "assistant",
					Content: []ContentBlock{block}, Timestamp: ts,
				})
				updateTimeBounds(&detail, ts)
				lastID = msgID
			}
			continue
		}

		if payloadType == "function_call_output" || payloadType == "custom_tool_call_output" {
			callID := stringValue(payload["call_id"])
			msgID := fmt.Sprintf("codex-%d", len(detail.Messages))
			m := Message{
				ID: msgID, ParentID: lastID, Role: "tool",
				Result:    payload["output"],
				Timestamp: ts, ToolUseID: callID, ToolName: callNames[callID],
			}
			detail.Messages = append(detail.Messages, m)
			updateTimeBounds(&detail, ts)
			lastID = msgID
			continue
		}

		if payloadType != "message" {
			continue
		}
		role := stringValue(payload["role"])
		if role != "user" && role != "assistant" && role != "developer" {
			continue
		}
		if role == "developer" {
			role = "system"
		}
		blocks := codexContentBlocks(payload["content"], role)
		if len(blocks) == 0 {
			continue
		}
		msgID := stringValue(payload["id"])
		if msgID == "" {
			msgID = fmt.Sprintf("codex-%d", len(detail.Messages))
		}
		m := Message{ID: msgID, ParentID: lastID, Role: role, Content: blocks, Timestamp: ts}
		detail.Messages = append(detail.Messages, m)
		updateTimeBounds(&detail, ts)
		lastID = msgID
	}
	return finishDetail(detail)
}

func codexSubagentSource(value any) bool {
	source, _ := value.(map[string]any)
	_, ok := source["subagent"]
	return ok
}

func codexContentBlocks(value any, role string) []ContentBlock {
	items, ok := value.([]any)
	if !ok {
		if s, ok := value.(string); ok && s != "" {
			return []ContentBlock{{Type: "text", Text: s}}
		}
		return nil
	}
	var blocks []ContentBlock
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		kind := stringValue(obj["type"])
		text := stringValue(obj["text"])
		switch kind {
		case "input_text", "output_text":
			if _, present := obj["text"].(string); present {
				blocks = append(blocks, ContentBlock{Type: "text", Text: text})
			}
		case "input_image":
			if source := parseCodexImageURL(stringValue(obj["image_url"])); source != nil {
				blocks = append(blocks, ContentBlock{Type: "image", Source: source})
			}
		default:
			if text != "" {
				blocks = append(blocks, ContentBlock{Type: "text", Text: text})
			}
		}
	}
	return blocks
}

func parseCodexImageURL(url string) map[string]any {
	const prefix = "data:"
	if !strings.HasPrefix(url, prefix) {
		if url != "" {
			return map[string]any{"type": "url", "url": url}
		}
		return nil
	}
	rest := url[len(prefix):]
	semi := strings.Index(rest, ";")
	comma := strings.Index(rest, ",")
	if semi < 0 || comma < 0 || comma < semi {
		return nil
	}
	mediaType := rest[:semi]
	data := rest[comma+1:]
	return map[string]any{"type": "base64", "media_type": mediaType, "data": data}
}
