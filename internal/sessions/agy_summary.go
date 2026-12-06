package sessions

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func discoverAgyIn(root string, includeSubagents bool, _ *recentPlan) ([]Summary, error) {
	paths, err := filepath.Glob(filepath.Join(root, "conversations", "*.db"))
	if err != nil {
		return nil, err
	}
	var rawItems []Summary
	var failures []error
	for _, path := range paths {
		item, err := agySummaryFile(path)
		if err != nil {
			failures = append(failures, fmt.Errorf("read agy session %s: %w", path, err))
			continue
		}
		rawItems = append(rawItems, item)
	}
	meta, metaErr := agySummaryMeta(filepath.Join(root, "conversation_summaries.db"), "")
	if metaErr != nil {
		failures = append(failures, metaErr)
	}
	items := make([]Summary, 0, len(rawItems))
	for _, item := range rawItems {
		if m, ok := meta[item.ID]; ok {
			if m.title != "" {
				item.Title = m.title
			}
			if m.isSubagent {
				item.IsSubagent = true
			}
		}
		if includeSubagents || !item.IsSubagent {
			items = append(items, item)
		}
	}
	return items, errors.Join(failures...)
}

func readAgySession(path string) (Session, error) {
	detail, err := ParseAgySessionFile(path)
	if err != nil {
		return detail, err
	}
	meta, err := agySummaryMeta(filepath.Join(filepath.Dir(filepath.Dir(path)), "conversation_summaries.db"), detail.ID)
	if err != nil {
		return detail, err
	}
	if m, ok := meta[detail.ID]; ok {
		if m.title != "" {
			detail.Title = m.title
		}
		if m.isSubagent {
			detail.IsSubagent = true
		}
	}
	return detail, nil
}

type agySummaryRow struct {
	title      string
	isSubagent bool
}

func agySummaryMeta(path, id string) (map[string]agySummaryRow, error) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, nil
	}
	db, err := agyOpen(path, true)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	hasParent, hasDepth := agySummaryColumns(db)
	selectCols := `conversation_id,title`
	if hasParent {
		selectCols += `,parent_conversation_id`
	} else {
		selectCols += `,''`
	}
	if hasDepth {
		selectCols += `,nesting_depth`
	} else {
		selectCols += `,0`
	}
	query := `SELECT ` + selectCols + ` FROM conversation_summaries`
	var args []any
	if id != "" {
		query += ` WHERE conversation_id=?`
		args = append(args, id)
	}
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("read agy summaries %s: %w", path, err)
	}
	defer rows.Close()
	meta := make(map[string]agySummaryRow)
	for rows.Next() {
		var convID, title, parentID string
		var depth int
		if err := rows.Scan(&convID, &title, &parentID, &depth); err != nil {
			return nil, err
		}
		meta[convID] = agySummaryRow{
			title:      title,
			isSubagent: parentID != "" || depth > 0,
		}
	}
	return meta, rows.Err()
}

func agySummaryColumns(db *sql.DB) (hasParent, hasDepth bool) {
	rows, err := db.Query(`PRAGMA table_info(conversation_summaries)`)
	if err != nil {
		return false, false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return false, false
		}
		switch name {
		case "parent_conversation_id":
			hasParent = true
		case "nesting_depth":
			hasDepth = true
		}
	}
	return hasParent, hasDepth
}

func summarizeAgy(item Summary, _ bool) (Summary, error) {
	if !item.collectUserPrompts {
		item.UserPrompts = nil
	}
	return item, nil
}

func agySummaryFile(path string) (Summary, error) {
	item := Summary{Agent: "agy", Source: path}
	db, err := agyOpen(path, true)
	if err != nil {
		return item, err
	}
	defer db.Close()
	item, err = agyHeader(db, path)
	if err != nil {
		return item, err
	}
	// The timeline already decodes every user step, so keep the prompts the home search needs.
	item.collectUserPrompts = true
	err = agyTimeline(db, &item)
	item.collectUserPrompts = false
	return item, err
}

func agyHeader(db *sql.DB, path string) (Summary, error) {
	item := Summary{Agent: "agy", Source: path}
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return item, err
	}
	if version != 1 {
		return item, fmt.Errorf("unsupported agy SQLite user_version %d", version)
	}
	if err := db.QueryRow(`SELECT cascade_id FROM trajectory_meta LIMIT 1`).Scan(&item.ID); err != nil {
		return item, fmt.Errorf("read agy trajectory identity: %w", err)
	}
	var raw []byte
	err := db.QueryRow(`SELECT data FROM trajectory_metadata_blob WHERE id='main'`).Scan(&raw)
	if err != nil && err != sql.ErrNoRows {
		return item, err
	}
	if len(raw) > 0 {
		meta, err := agyDecode(raw)
		if err != nil {
			return item, err
		}
		item.Workspace = agyWorkspace(meta.text(7))
		item.StartedAt, err = agyTime(meta.bytes(2))
		if err != nil {
			return item, err
		}
		item.IsSubagent = meta.text(5) != "" || meta.integer(17) > 0
	}
	return item, nil
}

func agyTimeline(db *sql.DB, item *Summary) error {
	rows, err := db.Query(`SELECT idx,step_payload,step_format FROM steps ORDER BY idx`)
	if err != nil {
		return err
	}
	defer rows.Close()
	item.MessageCount, item.TurnCount = 0, 0
	item.FirstUserMessage, item.LatestUserMessage = "", ""
	item.UserPrompts = nil
	for rows.Next() {
		var idx, format int
		var raw []byte
		if err := rows.Scan(&idx, &raw, &format); err != nil {
			return err
		}
		if format != 0 {
			return fmt.Errorf("unsupported agy step format %d", format)
		}
		p, err := agyDecode(raw)
		if err != nil {
			return fmt.Errorf("agy step %d: %w", idx, err)
		}
		meta, err := agyDecode(p.bytes(5))
		if err != nil {
			return fmt.Errorf("agy step %d metadata: %w", idx, err)
		}
		kind := p.integer(1)
		visible := kind == 14 || kind == 15 || len(meta.bytes(4)) > 0
		if !visible && len(p.bytes(114)) > 0 {
			system, err := agyDecode(p.bytes(114))
			if err != nil {
				return fmt.Errorf("agy step %d: %w", idx, err)
			}
			visible = system.text(1) != ""
		}
		if !visible {
			continue
		}
		if err := agySummaryTimestamp(item, meta); err != nil {
			return fmt.Errorf("agy step %d: %w", idx, err)
		}
		item.MessageCount++
		if kind == 14 {
			user, err := agyDecode(p.bytes(19))
			if err != nil {
				return fmt.Errorf("agy step %d user: %w", idx, err)
			}
			text := user.text(2)
			item.addUserMessage(text)
			if item.Title == "" && isSessionPreview(text) {
				item.Title = oneLine(text, 96)
			}
		}
	}
	return rows.Err()
}

func agySummaryTimestamp(item *Summary, meta agyProto) error {
	timestamp, err := agyTime(meta.bytes(1))
	if err != nil {
		return err
	}
	if item.StartedAt == "" || timestamp != "" && timestamp < item.StartedAt {
		item.StartedAt = timestamp
	}
	if timestamp > item.UpdatedAt {
		item.UpdatedAt = timestamp
	}
	return nil
}
