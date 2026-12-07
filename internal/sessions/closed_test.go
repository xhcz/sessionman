package sessions

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xhcz/sessionman/internal/nativedirs"
)

func isolateSessionsEnv(t *testing.T, home string) {
	t.Helper()
	for _, name := range nativedirs.IsolatedEnvNames() {
		t.Setenv(name, "")
	}
	t.Setenv("HOME", home)
	if err := nativedirs.ApplyToProcess(nativedirs.Dirs{}); err != nil {
		t.Fatalf("reset nativedirs: %v", err)
	}
}

func seedLegacyClosedDB(t *testing.T, path, agent, id string, closedAt time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	slash := filepath.ToSlash(path)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	u := url.URL{Scheme: "file", Path: slash}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS closed_sessions (agent TEXT NOT NULL, session_id TEXT NOT NULL, closed_at INTEGER NOT NULL, PRIMARY KEY (agent, session_id))`); err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO closed_sessions (agent, session_id, closed_at) VALUES (?, ?, ?)`, agent, id, closedAt.UnixNano()); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
}

func TestClosedSessionsNativePathAndLegacyFallback(t *testing.T) {
	home := t.TempDir()
	isolateSessionsEnv(t, home)
	svc := Service{HomeDir: home}

	// Empty state returns ok=false without creating ~/.sessionman.
	if _, ok, err := svc.LatestClosed(); err != nil || ok {
		t.Fatalf("initial LatestClosed() = ok=%v err=%v, want false, nil", ok, err)
	}

	// Legacy fallback works when the new DB does not exist yet.
	legacyTime := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	legacyPath := filepath.Join(home, ".sessionman", "closed-sessions.db")
	seedLegacyClosedDB(t, legacyPath, "claude", "legacy-session-1", legacyTime)

	got, ok, err := svc.LatestClosed()
	if err != nil || !ok {
		t.Fatalf("LatestClosed() with legacy DB = %+v, ok=%v, err=%v", got, ok, err)
	}
	if got.Agent != "claude" || got.ID != "legacy-session-1" || !got.ClosedAt.Equal(legacyTime) {
		t.Fatalf("legacy LatestClosed() = %+v, want claude/legacy-session-1 @ %v", got, legacyTime)
	}

	// Saving in native mode writes to ~/.local/state/sessionman/closed-sessions.db and overrides legacy.
	newTime := legacyTime.Add(10 * time.Minute)
	if err := svc.SaveClosed("codex", "new-session-2", newTime); err != nil {
		t.Fatalf("SaveClosed: %v", err)
	}
	wantNewPath := filepath.Join(home, ".local", "state", "sessionman", "closed-sessions.db")
	if _, err := os.Stat(wantNewPath); err != nil {
		t.Fatalf("expected native closed DB at %s: %v", wantNewPath, err)
	}
	got, ok, err = svc.LatestClosed()
	if err != nil || !ok {
		t.Fatalf("LatestClosed() after SaveClosed = %+v, ok=%v, err=%v", got, ok, err)
	}
	if got.Agent != "codex" || got.ID != "new-session-2" || !got.ClosedAt.Equal(newTime) {
		t.Fatalf("LatestClosed() = %+v, want codex/new-session-2 @ %v", got, newTime)
	}

	// Upsert keeps MAX(closed_at) when an older timestamp arrives for the same key.
	if err := svc.SaveClosed("codex", "new-session-2", legacyTime); err != nil {
		t.Fatalf("SaveClosed older timestamp: %v", err)
	}
	got, ok, err = svc.LatestClosed()
	if err != nil || !ok || !got.ClosedAt.Equal(newTime) {
		t.Fatalf("LatestClosed() after older upsert = %+v, ok=%v, err=%v; want timestamp %v", got, ok, err, newTime)
	}
}

func TestClosedSessionsIsolatedUnderSessionDir(t *testing.T) {
	home := t.TempDir()
	sessionDir := filepath.Join(t.TempDir(), "isolated-sessions")
	isolateSessionsEnv(t, home)

	// Seed a legacy DB under home; SM_SESSION_DIR must NOT read or create anything under ~/.sessionman.
	legacyTime := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	seedLegacyClosedDB(t, filepath.Join(home, ".sessionman", "closed-sessions.db"), "claude", "legacy-should-not-leak", legacyTime)

	// Also test without ~/.sessionman existing at all.
	if err := os.RemoveAll(filepath.Join(home, ".sessionman")); err != nil {
		t.Fatal(err)
	}

	t.Setenv("SM_SESSION_DIR", sessionDir)
	svc := Service{HomeDir: home}

	if _, ok, err := svc.LatestClosed(); err != nil || ok {
		t.Fatalf("isolated empty LatestClosed() = ok=%v err=%v, want false, nil", ok, err)
	}

	closedAt := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	if err := svc.SaveClosed("pi", "pi-isolated-1", closedAt); err != nil {
		t.Fatalf("SaveClosed under SM_SESSION_DIR: %v", err)
	}

	wantDB := filepath.Join(sessionDir, ".sessionman-closed.db")
	if _, err := os.Stat(wantDB); err != nil {
		t.Fatalf("expected isolated DB at %s: %v", wantDB, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".sessionman")); !os.IsNotExist(err) {
		t.Fatalf("~/.sessionman should not be created under SM_SESSION_DIR, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "state", "sessionman", "closed-sessions.db")); !os.IsNotExist(err) {
		t.Fatalf("native state closed-sessions.db should not be created under SM_SESSION_DIR, stat err=%v", err)
	}

	got, ok, err := svc.LatestClosed()
	if err != nil || !ok {
		t.Fatalf("isolated LatestClosed() = %+v, ok=%v, err=%v", got, ok, err)
	}
	if got.Agent != "pi" || got.ID != "pi-isolated-1" || !got.ClosedAt.Equal(closedAt) {
		t.Fatalf("isolated LatestClosed() = %+v, want pi/pi-isolated-1 @ %v", got, closedAt)
	}
}

func TestClosedSessionsDoesNotLeakLegacyWhenSessionDirSet(t *testing.T) {
	home := t.TempDir()
	sessionDir := filepath.Join(t.TempDir(), "isolated-sessions")
	isolateSessionsEnv(t, home)
	seedLegacyClosedDB(t, filepath.Join(home, ".sessionman", "closed-sessions.db"), "claude", "legacy-only", time.Now().UTC())

	t.Setenv("SM_SESSION_DIR", sessionDir)
	svc := Service{HomeDir: home}

	got, ok, err := svc.LatestClosed()
	if err != nil || ok {
		t.Fatalf("LatestClosed() with SM_SESSION_DIR set leaked legacy row: got=%+v ok=%v err=%v", got, ok, err)
	}
}

func TestLatestClosedHandlesEmptyUninitializedDB(t *testing.T) {
	home := t.TempDir()
	isolateSessionsEnv(t, home)
	svc := Service{HomeDir: home}

	dbPath := svc.closedPath()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	// Create an empty 0-byte file (valid empty SQLite DB without closed_sessions table).
	if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	got, ok, err := svc.LatestClosed()
	if err != nil || ok {
		t.Fatalf("LatestClosed() on uninitialized DB = %+v, ok=%v, err=%v; want ok=false, err=nil", got, ok, err)
	}
}

func TestHasSession(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	isolateSessionsEnv(t, home)
	svc := Service{HomeDir: home}

	sessionID := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	if svc.HasSession("claude", sessionID) {
		t.Fatalf("HasSession returned true before session file existed")
	}

	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	records := SerializeClaude(Session{
		ID:           sessionID,
		Provider:     "claude",
		Workspace:    workspace,
		StartedAt:    now,
		UpdatedAt:    now,
		MessageCount: 1,
		Messages: []Message{{
			ID:        "u-1",
			Role:      "user",
			Content:   []ContentBlock{{Type: "text", Text: "hello"}},
			Timestamp: now,
		}},
	})
	projectDir := filepath.Join(home, ".claude", "projects", strings.ReplaceAll(workspace, "/", "-"))
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(projectDir, sessionID+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for _, rec := range records {
		if err := enc.Encode(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if !svc.HasSession("claude", sessionID) {
		t.Fatalf("HasSession returned false for existing claude session")
	}
	if svc.HasSession("claude", "non-existent") {
		t.Fatalf("HasSession returned true for missing ID")
	}
	if svc.HasSession("unknown", sessionID) {
		t.Fatalf("HasSession returned true for unknown agent")
	}
}

func TestHasTopLevelSessionExcludesAgySubagentFromSummaries(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	isolateSessionsEnv(t, home)
	svc := Service{HomeDir: home}

	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	appDataDir := filepath.Join(home, ".gemini", "antigravity-cli")

	parentID, err := WriteAgySessionFile(Session{
		Provider:     "agy",
		Workspace:    workspace,
		StartedAt:    now,
		UpdatedAt:    now,
		MessageCount: 1,
		Messages: []Message{{
			ID:        "u-parent",
			Role:      "user",
			Content:   []ContentBlock{{Type: "text", Text: "parent"}},
			Timestamp: now,
		}},
	}, appDataDir)
	if err != nil {
		t.Fatalf("WriteAgySessionFile parent: %v", err)
	}
	childID, err := WriteAgySessionFile(Session{
		Provider:     "agy",
		Workspace:    workspace,
		StartedAt:    now,
		UpdatedAt:    now,
		MessageCount: 1,
		Messages: []Message{{
			ID:        "u-child",
			Role:      "user",
			Content:   []ContentBlock{{Type: "text", Text: "child"}},
			Timestamp: now,
		}},
	}, appDataDir)
	if err != nil {
		t.Fatalf("WriteAgySessionFile child: %v", err)
	}

	db, err := agyOpen(filepath.Join(appDataDir, "conversation_summaries.db"), false)
	if err != nil {
		t.Fatalf("agyOpen summaries: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE conversation_summaries SET parent_conversation_id=?, nesting_depth=1 WHERE conversation_id=?`, parentID, childID); err != nil {
		t.Fatalf("update child summary: %v", err)
	}

	if !svc.HasTopLevelSession("agy", parentID) {
		t.Fatalf("HasTopLevelSession returned false for parent %s", parentID)
	}
	if svc.HasTopLevelSession("agy", childID) {
		t.Fatalf("HasTopLevelSession returned true for subagent %s", childID)
	}
	if !svc.HasSession("agy", childID) {
		t.Fatalf("HasSession returned false for existing subagent %s", childID)
	}
}
