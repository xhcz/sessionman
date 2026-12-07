package offload

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xhcz/sessionman/internal/sessions"
)

const (
	HeadUsers        = 2
	TailUsers        = 3
	TurnThreshold    = 7
	HistoryPrefix    = "Offloaded conversation history: "
	HistorySuffix    = " — read it when earlier context is needed."
	HistoryRetention = 30 * 24 * time.Hour
)

type Disposition int

const (
	Keep Disposition = iota
	Offload
	Delete
)

type Turn struct {
	Start int
	End   int
}

type AutoTrimResult struct {
	Session        sessions.Session
	TurnsBefore    int
	TurnsAfter     int
	OffloadedTurns int
	OffloadPath    string
	Offloaded      bool
}

func HistoryDir(homeDir string) string {
	return filepath.Join(homeDir, ".local", "state", "sessionman", "history")
}

func IsHistoryFilename(name string) bool {
	return strings.HasPrefix(name, "offload-") && strings.HasSuffix(name, ".yaml")
}

func Turns(messages []sessions.Message) []Turn {
	var turns []Turn
	for i, message := range messages {
		if message.Role == "user" {
			if len(turns) > 0 {
				turns[len(turns)-1].End = i
			}
			turns = append(turns, Turn{Start: i, End: len(messages)})
		}
	}
	return turns
}

func OffloadTurnCount(messages []sessions.Message) int {
	turns := Turns(messages)
	if len(turns) <= HeadUsers+TailUsers {
		return 0
	}
	return len(turns) - HeadUsers - TailUsers
}

func ExceedsTurnThreshold(messages []sessions.Message) bool {
	return len(Turns(messages)) > TurnThreshold
}

func HistoryMessage(path string, lines, turns int) sessions.Message {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic(err)
	}
	return sessions.Message{
		ID:   fmt.Sprintf("fresh-%x", buf),
		Role: "user",
		Content: []sessions.ContentBlock{{
			Type: "text",
			Text: fmt.Sprintf("%s%s — %d lines, %d turns%s", HistoryPrefix, path, lines, turns, HistorySuffix),
		}},
	}
}

func HistoryPath(msg sessions.Message) (string, bool) {
	if msg.Role != "user" || len(msg.Content) != 1 || msg.Content[0].Type != "text" {
		return "", false
	}
	text := msg.Content[0].Text
	if !strings.HasPrefix(text, HistoryPrefix) || !strings.HasSuffix(text, HistorySuffix) {
		return "", false
	}
	path := strings.TrimSuffix(strings.TrimPrefix(text, HistoryPrefix), HistorySuffix)
	if index := strings.LastIndex(path, " — "); index >= 0 {
		var lines, turns int
		if _, err := fmt.Sscanf(path[index:], " — %d lines, %d turns", &lines, &turns); err == nil {
			path = path[:index]
		}
	}
	if path == "" {
		return "", false
	}
	return path, true
}

func FillTimestamps(messages []sessions.Message, now time.Time) []sessions.Message {
	if now.IsZero() {
		now = time.Now()
	}
	ts := now.UTC().Format(time.RFC3339)
	out := make([]sessions.Message, len(messages))
	for i, message := range messages {
		if message.Timestamp == "" {
			message.Timestamp = message.RecordedAt
		}
		if message.Timestamp == "" {
			message.Timestamp = ts
		}
		out[i] = message
	}
	return out
}

func WriteHistory(history sessions.Session, homeDir string, logGC func(error)) (sessions.Message, string, error) {
	history.Messages = sessions.RechainMessages(history.Messages)
	history.MessageCount = len(history.Messages)
	encoded, err := encodeHistoryYAML(history)
	if err != nil {
		return sessions.Message{}, "", fmt.Errorf("encode offload history: %w", err)
	}
	dir := HistoryDir(homeDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return sessions.Message{}, "", fmt.Errorf("create offload directory: %w", err)
	}
	file, err := os.CreateTemp(dir, "offload-*.yaml")
	if err != nil {
		return sessions.Message{}, "", fmt.Errorf("create offload file: %w", err)
	}
	_, err = file.Write(encoded)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(file.Name())
		return sessions.Message{}, "", fmt.Errorf("write offload file %s: %w", file.Name(), err)
	}
	if gcErr := GCHistoryFiles(homeDir, file.Name(), time.Now(), HistoryRetention); gcErr != nil && logGC != nil {
		logGC(gcErr)
	}
	msg := HistoryMessage(file.Name(), bytes.Count(encoded, []byte("\n")), len(Turns(history.Messages)))
	return msg, file.Name(), nil
}

// Expand replaces any offload history pointer messages in detail with their
// original turns. Expand before selection or re-trimming so pointers never
// become selectable turns or get double-wrapped.
func Expand(detail sessions.Session) (sessions.Session, bool, error) {
	messages, restored, err := expandMessages(detail.Messages, make(map[string]bool))
	if err != nil {
		return sessions.Session{}, false, err
	}
	if restored {
		detail.Messages = sessions.SanitizeMessageIDs(sessions.SanitizeToolIDs(sessions.RechainMessages(FillTimestamps(messages, time.Now()))))
		detail.MessageCount = len(detail.Messages)
	}
	return detail, restored, nil
}

func expandMessages(messages []sessions.Message, active map[string]bool) ([]sessions.Message, bool, error) {
	var out []sessions.Message
	restored := false
	for _, message := range messages {
		path, ok := HistoryPath(message)
		if !ok {
			out = append(out, message)
			continue
		}
		path = filepath.Clean(path)
		if active[path] {
			return nil, false, fmt.Errorf("cyclic offload history reference: %s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, false, fmt.Errorf("read offload history %s: %w", path, err)
		}
		var history sessions.Session
		if err := unmarshalHistory(data, &history); err != nil {
			return nil, false, fmt.Errorf("parse offload history %s: %w", path, err)
		}
		if len(history.Messages) == 0 || len(Turns(history.Messages)) == 0 {
			return nil, false, fmt.Errorf("offload history %s contains no turns", path)
		}
		active[path] = true
		expanded, _, err := expandMessages(history.Messages, active)
		delete(active, path)
		if err != nil {
			return nil, false, err
		}
		out = append(out, expanded...)
		restored = true
	}
	return out, restored, nil
}

func ApplyTurns(detail sessions.Session, states []Disposition, homeDir string, logGC func(error)) (sessions.Session, string, error) {
	turns := Turns(detail.Messages)
	if len(states) != len(turns) {
		return sessions.Session{}, "", fmt.Errorf("turn selection count does not match session")
	}
	for _, state := range states {
		if state < Keep || state > Delete {
			return sessions.Session{}, "", fmt.Errorf("invalid turn selection")
		}
	}
	prefixEnd := len(detail.Messages)
	if len(turns) > 0 {
		prefixEnd = turns[0].Start
	}
	messages := append([]sessions.Message(nil), detail.Messages[:prefixEnd]...)
	var offloadPath string
	for i := 0; i < len(turns); {
		turn := turns[i]
		switch states[i] {
		case Keep:
			messages = append(messages, detail.Messages[turn.Start:turn.End]...)
		case Offload:
			end := i + 1
			for end < len(turns) && states[end] == Offload {
				end++
			}
			history := detail
			history.Messages = detail.Messages[turn.Start:turns[end-1].End]
			pointer, path, err := WriteHistory(history, homeDir, logGC)
			if err != nil {
				return sessions.Session{}, "", err
			}
			offloadPath = path
			messages = append(messages, pointer)
			i = end
			continue
		case Delete:
		}
		i++
	}

	detail.Messages = sessions.SanitizeMessageIDs(sessions.SanitizeToolIDs(sessions.RechainMessages(FillTimestamps(messages, time.Now()))))
	detail.MessageCount = len(detail.Messages)
	return detail, offloadPath, nil
}

func AutoTrim(detail sessions.Session, homeDir string, logGC func(error)) (AutoTrimResult, error) {
	expanded, _, err := Expand(detail)
	if err != nil {
		return AutoTrimResult{}, err
	}
	turns := Turns(expanded.Messages)
	if len(turns) <= HeadUsers+TailUsers {
		return AutoTrimResult{
			Session:        expanded,
			TurnsBefore:    len(turns),
			TurnsAfter:     len(turns),
			OffloadedTurns: 0,
			Offloaded:      false,
		}, nil
	}
	states := make([]Disposition, len(turns))
	offloadedTurns := 0
	for i := range states {
		if i >= HeadUsers && i < len(turns)-TailUsers {
			states[i] = Offload
			offloadedTurns++
		}
	}
	trimmed, offloadPath, err := ApplyTurns(expanded, states, homeDir, logGC)
	if err != nil {
		return AutoTrimResult{}, err
	}
	return AutoTrimResult{
		Session:        trimmed,
		TurnsBefore:    len(turns),
		TurnsAfter:     len(Turns(trimmed.Messages)),
		OffloadedTurns: offloadedTurns,
		OffloadPath:    offloadPath,
		Offloaded:      true,
	}, nil
}
