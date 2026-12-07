package offload

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/sessions"
)

func isolateEnv(t *testing.T, home string) {
	t.Helper()
	for _, name := range nativedirs.IsolatedEnvNames() {
		t.Setenv(name, "")
	}
	t.Setenv("HOME", home)
	if err := nativedirs.ApplyToProcess(nativedirs.Dirs{}); err != nil {
		t.Fatalf("reset nativedirs: %v", err)
	}
}

func makeSession(turns int) sessions.Session {
	baseTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	msgs := make([]sessions.Message, 0, turns*2)
	prevID := ""
	for i := 1; i <= turns; i++ {
		uID := fmt.Sprintf("u-%d", i)
		aID := fmt.Sprintf("a-%d", i)
		msgs = append(msgs,
			sessions.Message{
				ID:        uID,
				ParentID:  prevID,
				Role:      "user",
				Content:   []sessions.ContentBlock{{Type: "text", Text: fmt.Sprintf("user prompt turn %d", i)}},
				Timestamp: baseTime.Add(time.Duration(i*2-1) * time.Minute).Format(time.RFC3339Nano),
			},
			sessions.Message{
				ID:        aID,
				ParentID:  uID,
				Role:      "assistant",
				Content:   []sessions.ContentBlock{{Type: "text", Text: fmt.Sprintf("assistant reply turn %d", i)}},
				Timestamp: baseTime.Add(time.Duration(i*2) * time.Minute).Format(time.RFC3339Nano),
			},
		)
		prevID = aID
	}
	return sessions.Session{
		ID:           "sess-test",
		Provider:     "pi",
		Workspace:    "/tmp/work",
		StartedAt:    baseTime.Format(time.RFC3339Nano),
		UpdatedAt:    baseTime.Add(time.Duration(turns*2) * time.Minute).Format(time.RFC3339Nano),
		MessageCount: len(msgs),
		Messages:     msgs,
	}
}

func listHistoryFiles(t *testing.T, home string) []string {
	t.Helper()
	entries, err := os.ReadDir(HistoryDir(home))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if IsHistoryFilename(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names
}

func TestAutoTrimOverFiveTurns(t *testing.T) {
	home := t.TempDir()
	isolateEnv(t, home)

	detail := makeSession(8)
	res, err := AutoTrim(detail, home, nil)
	if err != nil {
		t.Fatalf("AutoTrim: %v", err)
	}
	if !res.Offloaded {
		t.Fatal("expected Offloaded=true")
	}
	if res.TurnsBefore != 8 {
		t.Fatalf("TurnsBefore = %d, want 8", res.TurnsBefore)
	}
	if res.TurnsAfter != 6 {
		t.Fatalf("TurnsAfter = %d, want 6", res.TurnsAfter)
	}
	if res.OffloadedTurns != 3 {
		t.Fatalf("OffloadedTurns = %d, want 3", res.OffloadedTurns)
	}
	if res.OffloadPath == "" {
		t.Fatal("expected non-empty OffloadPath")
	}
	if _, err := os.Stat(res.OffloadPath); err != nil {
		t.Fatalf("expected offload file %s to exist: %v", res.OffloadPath, err)
	}
	if files := listHistoryFiles(t, home); len(files) != 1 {
		t.Fatalf("history files = %v, want 1", files)
	}
	// Head 2 turns (4 msgs) + 1 pointer + Tail 3 turns (6 msgs) = 11 msgs.
	if len(res.Session.Messages) != 11 {
		t.Fatalf("trimmed messages = %d, want 11", len(res.Session.Messages))
	}
	ptrPath, ok := HistoryPath(res.Session.Messages[4])
	if !ok || ptrPath != res.OffloadPath {
		t.Fatalf("HistoryPath(msg[4]) = (%q, %v), want (%q, true)", ptrPath, ok, res.OffloadPath)
	}

	expanded, restored, err := Expand(res.Session)
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if !restored {
		t.Fatal("expected Expand restored=true")
	}
	if gotTurns := len(Turns(expanded.Messages)); gotTurns != 8 {
		t.Fatalf("expanded turns = %d, want 8", gotTurns)
	}
	for i := 1; i <= 8; i++ {
		wantUser := fmt.Sprintf("user prompt turn %d", i)
		gotUser := sessions.MessageText(expanded.Messages[(i-1)*2])
		if gotUser != wantUser {
			t.Errorf("turn %d user = %q, want %q", i, gotUser, wantUser)
		}
		wantAsst := fmt.Sprintf("assistant reply turn %d", i)
		gotAsst := sessions.MessageText(expanded.Messages[(i-1)*2+1])
		if gotAsst != wantAsst {
			t.Errorf("turn %d assistant = %q, want %q", i, gotAsst, wantAsst)
		}
	}
}

func TestAutoTrimNoOpAtOrBelowFiveTurns(t *testing.T) {
	for _, n := range []int{0, 1, 3, 5} {
		t.Run(fmt.Sprintf("%d_turns", n), func(t *testing.T) {
			home := t.TempDir()
			isolateEnv(t, home)

			detail := makeSession(n)
			res, err := AutoTrim(detail, home, nil)
			if err != nil {
				t.Fatalf("AutoTrim: %v", err)
			}
			if res.Offloaded {
				t.Fatalf("expected Offloaded=false for %d turns", n)
			}
			if res.TurnsBefore != n || res.TurnsAfter != n {
				t.Fatalf("TurnsBefore=%d TurnsAfter=%d, want %d/%d", res.TurnsBefore, res.TurnsAfter, n, n)
			}
			if res.OffloadedTurns != 0 {
				t.Fatalf("OffloadedTurns = %d, want 0", res.OffloadedTurns)
			}
			if res.OffloadPath != "" {
				t.Fatalf("OffloadPath = %q, want empty", res.OffloadPath)
			}
			if len(res.Session.Messages) != len(detail.Messages) {
				t.Fatalf("messages count = %d, want %d", len(res.Session.Messages), len(detail.Messages))
			}
			if files := listHistoryFiles(t, home); len(files) != 0 {
				t.Fatalf("expected 0 offload files written, got %v", files)
			}
		})
	}
}

func TestAutoTrimRepeatedExpandsWithoutDoubleWrapping(t *testing.T) {
	home := t.TempDir()
	isolateEnv(t, home)

	// First AutoTrim on 8 turns -> offloads turns 3..5.
	res1, err := AutoTrim(makeSession(8), home, nil)
	if err != nil {
		t.Fatalf("first AutoTrim: %v", err)
	}
	if !res1.Offloaded || res1.OffloadedTurns != 3 {
		t.Fatalf("first AutoTrim result = %+v", res1)
	}

	// Append 3 new turns (9, 10, 11) onto the trimmed session.
	next := res1.Session
	baseTime := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	prevID := next.Messages[len(next.Messages)-1].ID
	for i := 9; i <= 11; i++ {
		uID := fmt.Sprintf("u-%d", i)
		aID := fmt.Sprintf("a-%d", i)
		next.Messages = append(next.Messages,
			sessions.Message{
				ID:        uID,
				ParentID:  prevID,
				Role:      "user",
				Content:   []sessions.ContentBlock{{Type: "text", Text: fmt.Sprintf("user prompt turn %d", i)}},
				Timestamp: baseTime.Add(time.Duration(i*2-1) * time.Minute).Format(time.RFC3339Nano),
			},
			sessions.Message{
				ID:        aID,
				ParentID:  uID,
				Role:      "assistant",
				Content:   []sessions.ContentBlock{{Type: "text", Text: fmt.Sprintf("assistant reply turn %d", i)}},
				Timestamp: baseTime.Add(time.Duration(i*2) * time.Minute).Format(time.RFC3339Nano),
			},
		)
		prevID = aID
	}
	next.MessageCount = len(next.Messages)

	// Second AutoTrim must expand the prior offload first, then offload turns 3..8 in a single flat file.
	res2, err := AutoTrim(next, home, nil)
	if err != nil {
		t.Fatalf("second AutoTrim: %v", err)
	}
	if !res2.Offloaded {
		t.Fatal("expected second AutoTrim Offloaded=true")
	}
	if res2.TurnsBefore != 11 {
		t.Fatalf("second TurnsBefore = %d, want 11", res2.TurnsBefore)
	}
	if res2.TurnsAfter != 6 {
		t.Fatalf("second TurnsAfter = %d, want 6", res2.TurnsAfter)
	}
	if res2.OffloadedTurns != 6 {
		t.Fatalf("second OffloadedTurns = %d, want 6", res2.OffloadedTurns)
	}
	if res2.OffloadPath == "" || res2.OffloadPath == res1.OffloadPath {
		t.Fatalf("second OffloadPath = %q, first = %q", res2.OffloadPath, res1.OffloadPath)
	}

	// Verify the second offload file does NOT reference the first offload file (no double-wrapping).
	raw2, err := os.ReadFile(res2.OffloadPath)
	if err != nil {
		t.Fatalf("read second offload file: %v", err)
	}
	if bytes.Contains(raw2, []byte(HistoryPrefix)) || bytes.Contains(raw2, []byte(filepath.Base(res1.OffloadPath))) {
		t.Fatalf("second offload file double-wrapped prior pointer:\n%s", string(raw2))
	}

	// Expanding res2 recovers all 11 turns cleanly.
	expanded, restored, err := Expand(res2.Session)
	if err != nil {
		t.Fatalf("Expand(res2): %v", err)
	}
	if !restored {
		t.Fatal("expected restored=true")
	}
	if len(Turns(expanded.Messages)) != 11 {
		t.Fatalf("expanded turns = %d, want 11", len(Turns(expanded.Messages)))
	}
	for i := 1; i <= 11; i++ {
		want := fmt.Sprintf("user prompt turn %d", i)
		got := sessions.MessageText(expanded.Messages[(i-1)*2])
		if got != want {
			t.Errorf("turn %d = %q, want %q", i, got, want)
		}
	}
}

func TestAutoTrimPriorOffloadBelowThresholdRestoresWithoutWriting(t *testing.T) {
	home := t.TempDir()
	isolateEnv(t, home)

	detail := makeSession(4)
	manual, firstPath, err := ApplyTurns(detail, []Disposition{Keep, Offload, Keep, Keep}, home, nil)
	if err != nil {
		t.Fatalf("ApplyTurns: %v", err)
	}
	if firstPath == "" {
		t.Fatal("expected manual offload path")
	}

	res, err := AutoTrim(manual, home, nil)
	if err != nil {
		t.Fatalf("AutoTrim: %v", err)
	}
	if res.Offloaded {
		t.Fatal("expected Offloaded=false when expanded turns <= 5")
	}
	if res.TurnsBefore != 4 || res.TurnsAfter != 4 {
		t.Fatalf("TurnsBefore=%d TurnsAfter=%d, want 4/4", res.TurnsBefore, res.TurnsAfter)
	}
	if files := listHistoryFiles(t, home); len(files) != 1 {
		t.Fatalf("expected no new offload file written, got %v", files)
	}
}

func TestHelpersAndYAMLTabRepair(t *testing.T) {
	home := t.TempDir()
	isolateEnv(t, home)

	if ExceedsTurnThreshold(makeSession(TurnThreshold).Messages) {
		t.Fatalf("expected ExceedsTurnThreshold(%d) = false", TurnThreshold)
	}
	if !ExceedsTurnThreshold(makeSession(TurnThreshold + 1).Messages) {
		t.Fatalf("expected ExceedsTurnThreshold(%d) = true", TurnThreshold+1)
	}
	if got := OffloadTurnCount(makeSession(5).Messages); got != 0 {
		t.Fatalf("OffloadTurnCount(5) = %d, want 0", got)
	}
	if got := OffloadTurnCount(makeSession(8).Messages); got != 3 {
		t.Fatalf("OffloadTurnCount(8) = %d, want 3", got)
	}

	msg := HistoryMessage("/tmp/offload-1.yaml", 42, 3)
	path, ok := HistoryPath(msg)
	if !ok || path != "/tmp/offload-1.yaml" {
		t.Fatalf("HistoryPath = (%q, %v), want (/tmp/offload-1.yaml, true)", path, ok)
	}
	if _, ok := HistoryPath(sessions.Message{Role: "assistant", Content: msg.Content}); ok {
		t.Fatal("expected HistoryPath to reject assistant message")
	}

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	filled := FillTimestamps([]sessions.Message{
		{ID: "1", Timestamp: "2026-01-01T00:00:00Z"},
		{ID: "2", RecordedAt: "2026-02-02T00:00:00Z"},
		{ID: "3"},
	}, now)
	if filled[0].Timestamp != "2026-01-01T00:00:00Z" || filled[1].Timestamp != "2026-02-02T00:00:00Z" || filled[2].Timestamp != "2026-12-06T12:00:00Z" {
		t.Fatalf("unexpected FillTimestamps result: %+v", filled)
	}

	// Leading-tab multiline text round-trips cleanly through WriteHistory + Expand.
	tabSession := makeSession(1)
	tabText := "\tindented line 1\n\tindented line 2"
	tabSession.Messages[1].Content[0].Text = tabText
	ptr, _, err := WriteHistory(tabSession, home, nil)
	if err != nil {
		t.Fatalf("WriteHistory with leading tab: %v", err)
	}
	expanded, restored, err := Expand(sessions.Session{Messages: []sessions.Message{ptr}})
	if err != nil {
		t.Fatalf("Expand with leading tab: %v", err)
	}
	if !restored {
		t.Fatal("expected restored=true")
	}
	if got := sessions.MessageText(expanded.Messages[1]); got != tabText {
		t.Fatalf("tab text = %q, want %q", got, tabText)
	}

	// ApplyTurns Delete & validation errors.
	deleted, delPath, err := ApplyTurns(makeSession(3), []Disposition{Keep, Delete, Keep}, home, nil)
	if err != nil {
		t.Fatalf("ApplyTurns delete: %v", err)
	}
	if delPath != "" {
		t.Fatalf("expected empty offloadPath on delete, got %q", delPath)
	}
	if len(Turns(deleted.Messages)) != 2 {
		t.Fatalf("turns after delete = %d, want 2", len(Turns(deleted.Messages)))
	}
	if _, _, err := ApplyTurns(makeSession(2), []Disposition{Keep}, home, nil); err == nil {
		t.Fatal("expected error on mismatched state count")
	}
	if _, _, err := ApplyTurns(makeSession(1), []Disposition{Disposition(99)}, home, nil); err == nil {
		t.Fatal("expected error on invalid disposition")
	}

	// Cyclic offload detection.
	cyclePath := filepath.Join(HistoryDir(home), "offload-cycle.yaml")
	cycleYAML := fmt.Sprintf("messages:\n  - id: u1\n    role: user\n    content:\n      - type: text\n        text: %q\n",
		fmt.Sprintf("%s%s — 1 lines, 1 turns%s", HistoryPrefix, cyclePath, HistorySuffix))
	if err := os.WriteFile(cyclePath, []byte(cycleYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = Expand(sessions.Session{Messages: []sessions.Message{HistoryMessage(cyclePath, 1, 1)}})
	if err == nil || !strings.Contains(err.Error(), "cyclic offload history reference") {
		t.Fatalf("expected cyclic reference error, got %v", err)
	}
}

func TestGCHistoryFiles(t *testing.T) {
	home := t.TempDir()
	isolateEnv(t, home)
	histDir := HistoryDir(home)
	now := time.Now()
	expired := now.Add(-HistoryRetention - 48*time.Hour)
	recent := now.Add(-24 * time.Hour)

	writeDated := func(path string, content []byte, modTime time.Time) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, modTime, modTime); err != nil {
			t.Fatal(err)
		}
	}

	expiredOrphan := filepath.Join(histDir, "offload-orphan.yaml")
	expiredKept := filepath.Join(histDir, "offload-kept.yaml")
	expiredSubagentRef := filepath.Join(histDir, "offload-subagent-ref.yaml")
	freshFile := filepath.Join(histDir, "offload-fresh.yaml")
	nonMatching := filepath.Join(histDir, "notes.yaml")

	writeDated(expiredOrphan, []byte("id: orphan\n"), expired)
	writeDated(expiredKept, []byte("id: kept\n"), expired)
	writeDated(expiredSubagentRef, []byte("id: subagent\n"), expired)
	writeDated(freshFile, []byte("id: fresh\n"), recent)
	writeDated(nonMatching, []byte("id: notes\n"), expired)

	// Recent Pi ExternalSubagent session referencing expiredSubagentRef.
	piSubagentSession := filepath.Join(home, ".local", "state", "sessionman", "subagents", "agent-abc", "session.jsonl")
	writeDated(piSubagentSession, []byte(`{"type":"message","message":{"role":"user","content":"Offloaded conversation history: `+expiredSubagentRef+`"}}`+"\n"), recent)

	if err := GCHistoryFiles(home, expiredKept, now, HistoryRetention); err != nil {
		t.Fatalf("GCHistoryFiles: %v", err)
	}

	if _, err := os.Stat(expiredOrphan); !os.IsNotExist(err) {
		t.Fatalf("expected expiredOrphan to be deleted, err=%v", err)
	}
	for _, preserved := range []string{expiredKept, expiredSubagentRef, freshFile, nonMatching} {
		if _, err := os.Stat(preserved); err != nil {
			t.Fatalf("expected %s to be preserved, err=%v", preserved, err)
		}
	}
}
