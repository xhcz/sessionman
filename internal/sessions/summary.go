package sessions

import (
	"encoding/json"
	"io"
	"os"
	"time"
)

func summarizeJSONL(item Summary, includeCount bool) (Summary, error) {
	decode := jsonlRecordDecoder(item.Agent)
	scanLines := scanJSONLLines
	if item.Agent == "codex" {
		scanLines = scanCodexLines
	}
	if includeCount {
		item.MessageCount = 0
		item.TurnCount = 0
		item.FirstUserMessage, item.LatestUserMessage = "", ""
		item.UserPrompts = nil
		if item.Agent == "pi" {
			records, err := readJSONL(item.Source)
			if err != nil {
				return item, err
			}
			detail, _ := parsePi(item.Source, records)
			item.MessageCount = len(detail.Messages)
			for _, message := range detail.Messages {
				if message.Role == "user" {
					item.addUserMessage(TextContent(message.Content))
				}
			}
			return item, nil
		}
		lastRole := ""
		err := scanLines(item.Source, func(line []byte) bool {
			var record map[string]any
			if json.Unmarshal(line, &record) != nil {
				return false
			}
			detail := decode(record)
			count := len(detail.Messages)
			if item.Agent == "codex" && count > 0 && lastRole == "assistant" {
				payload, _ := record["payload"].(map[string]any)
				switch stringValue(payload["type"]) {
				case "reasoning", "function_call", "custom_tool_call":
					count--
				}
			}
			item.MessageCount += count
			for _, message := range detail.Messages {
				if message.Role == "user" {
					item.addUserMessage(TextContent(message.Content))
				}
				lastRole = message.Role
			}
			return false
		})
		return item, err
	}
	item.FirstUserMessage, item.LatestUserMessage = "", ""
	item.TurnCount = 0
	item.UserPrompts = nil
	err := scanLines(item.Source, func(line []byte) bool {
		user := false
		switch item.Agent {
		case "claude":
			var envelope struct{ Type string }
			user = json.Unmarshal(line, &envelope) == nil && envelope.Type == "user"
		case "codex":
			var envelope struct {
				Type    string
				Payload struct{ Type, Role string }
			}
			user = json.Unmarshal(line, &envelope) == nil && envelope.Type == "response_item" && envelope.Payload.Type == "message" && envelope.Payload.Role == "user"
		case "pi":
			var envelope struct {
				Type    string
				Message struct{ Role string }
			}
			user = json.Unmarshal(line, &envelope) == nil && envelope.Type == "message" && envelope.Message.Role == "user"
		}
		if !user {
			return false
		}
		var record map[string]any
		if json.Unmarshal(line, &record) != nil {
			return false
		}
		for _, message := range decode(record).Messages {
			text := TextContent(message.Content)
			if message.Role == "user" {
				item.addUserMessage(text)
			}
		}
		return false
	})
	return item, err
}

func jsonlUserRecord(agent string, record map[string]any) bool {
	kind := stringValue(record["type"])
	switch agent {
	case "claude":
		return kind == "user"
	case "codex":
		payload, _ := record["payload"].(map[string]any)
		return kind == "response_item" && stringValue(payload["type"]) == "message" && stringValue(payload["role"]) == "user"
	case "pi":
		message, _ := record["message"].(map[string]any)
		return kind == "message" && stringValue(message["role"]) == "user"
	default:
		return false
	}
}

func jsonlRecordDecoder(agent string) func(map[string]any) Session {
	var meta map[string]any
	var parse func(string, []map[string]any) (Session, bool)
	switch agent {
	case "claude":
		meta = map[string]any{"sessionId": "summary"}
		parse = parseClaude
	case "codex":
		meta = map[string]any{"type": "session_meta", "payload": map[string]any{"id": "summary"}}
		parse = parseCodex
	case "pi":
		meta = map[string]any{"type": "session", "id": "summary"}
		parse = parsePi
	}
	return func(record map[string]any) Session {
		detail, _ := parse("summary", []map[string]any{meta, record})
		return detail
	}
}

func sessionFileTimestamp(file io.ReaderAt, info os.FileInfo) string {
	timestamp := info.ModTime().UTC().Format(time.RFC3339Nano)
	_ = scanJSONLReverseReader(file, info.Size(), func(line []byte) bool {
		var record struct{ Timestamp any }
		if json.Unmarshal(line, &record) != nil {
			return false
		}
		value := record.Timestamp
		if value == nil {
			var nested struct{ Message struct{ Timestamp any } }
			if json.Unmarshal(line, &nested) == nil {
				value = nested.Message.Timestamp
			}
		}
		if parsed := timeValue(value); parsed != "" {
			timestamp = parsed
			return true
		}
		return false
	})
	return timestamp
}
