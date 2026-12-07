package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/sessions"
)

func isolateAppEnv(t *testing.T, home string) {
	t.Helper()
	for _, name := range nativedirs.IsolatedEnvNames() {
		t.Setenv(name, "")
	}
	t.Setenv("HOME", home)
	if err := nativedirs.ApplyToProcess(nativedirs.Dirs{}); err != nil {
		t.Fatalf("reset nativedirs: %v", err)
	}
}

func writeDatedFile(t *testing.T, path string, content []byte, modTime time.Time) {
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

func assertExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("expected %s to exist, got err: %v", path, err)
	}
}

func assertNotExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be deleted, got err: %v", path, err)
	}
}

func TestGCOffloadHistoryRetentionAndNonMatchingEntries(t *testing.T) {
	home := t.TempDir()
	isolateAppEnv(t, home)
	histDir := offloadHistoryDir(home)
	now := time.Now()
	expiredTime := now.Add(-defaultOffloadRetention - 24*time.Hour)
	freshTime := now.Add(-defaultOffloadRetention + 24*time.Hour)

	expiredOffload := filepath.Join(histDir, "offload-expired-1.yaml")
	freshOffload := filepath.Join(histDir, "offload-fresh-1.yaml")
	writeDatedFile(t, expiredOffload, []byte("messages: []\n"), expiredTime)
	writeDatedFile(t, freshOffload, []byte("messages: []\n"), freshTime)

	// Non-matching regular files (older than retention) must NEVER be deleted.
	protectedFiles := []string{
		filepath.Join(histDir, "notes.yaml"),
		filepath.Join(histDir, "offload-notes.txt"),
		filepath.Join(histDir, "legacy.json"),
		filepath.Join(histDir, "other-file"),
	}
	for _, p := range protectedFiles {
		writeDatedFile(t, p, []byte("keep me\n"), expiredTime)
	}

	// Subdirectory matching the filename pattern must NEVER be deleted.
	dirMatch := filepath.Join(histDir, "offload-dir.yaml")
	if err := os.MkdirAll(dirMatch, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dirMatch, expiredTime, expiredTime); err != nil {
		t.Fatal(err)
	}

	// Symlink matching the filename pattern must NEVER be deleted.
	linkTarget := filepath.Join(home, "external-target.yaml")
	writeDatedFile(t, linkTarget, []byte("external\n"), expiredTime)
	symlinkMatch := filepath.Join(histDir, "offload-link.yaml")
	if err := os.Symlink(linkTarget, symlinkMatch); err != nil {
		t.Fatal(err)
	}

	if err := gcOffloadHistoryFiles(home, "", now, defaultOffloadRetention); err != nil {
		t.Fatalf("gcOffloadHistoryFiles: %v", err)
	}

	assertNotExists(t, expiredOffload)
	assertExists(t, freshOffload)
	for _, p := range protectedFiles {
		assertExists(t, p)
	}
	assertExists(t, dirMatch)
	assertExists(t, symlinkMatch)
	assertExists(t, linkTarget)
}

func TestGCOffloadHistoryPreservesKeepPathEvenWithShortRetention(t *testing.T) {
	home := t.TempDir()
	isolateAppEnv(t, home)
	histDir := offloadHistoryDir(home)
	now := time.Now()
	past := now.Add(-time.Hour)

	keepPath := filepath.Join(histDir, "offload-keep.yaml")
	otherExpired := filepath.Join(histDir, "offload-other.yaml")
	writeDatedFile(t, keepPath, []byte("id: keep\n"), past)
	writeDatedFile(t, otherExpired, []byte("id: other\n"), past)

	if err := gcOffloadHistoryFiles(home, keepPath, now, time.Nanosecond); err != nil {
		t.Fatalf("gcOffloadHistoryFiles: %v", err)
	}

	assertExists(t, keepPath)
	assertNotExists(t, otherExpired)
}

func TestGCOffloadHistoryPreservesReferencedByNewerOffloadAndChains(t *testing.T) {
	home := t.TempDir()
	isolateAppEnv(t, home)
	histDir := offloadHistoryDir(home)
	now := time.Now()
	expiredTime := now.Add(-45 * 24 * time.Hour)
	freshTime := now.Add(-2 * 24 * time.Hour)

	expiredChainedLeaf := filepath.Join(histDir, "offload-expired-leaf.yaml")
	expiredMiddle := filepath.Join(histDir, "offload-expired-mid.yaml")
	expiredOrphan := filepath.Join(histDir, "offload-expired-orphan.yaml")
	freshOffload := filepath.Join(histDir, "offload-fresh-top.yaml")

	writeDatedFile(t, expiredChainedLeaf, []byte("id: leaf\n"), expiredTime)
	writeDatedFile(t, expiredMiddle, []byte("text: Offloaded conversation history: "+expiredChainedLeaf+"\n"), expiredTime)
	writeDatedFile(t, expiredOrphan, []byte("id: orphan\n"), expiredTime)
	writeDatedFile(t, freshOffload, []byte("text: Offloaded conversation history: "+expiredMiddle+"\n"), freshTime)

	if err := gcOffloadHistoryFiles(home, "", now, defaultOffloadRetention); err != nil {
		t.Fatalf("gcOffloadHistoryFiles: %v", err)
	}

	assertExists(t, freshOffload)
	assertExists(t, expiredMiddle)
	assertExists(t, expiredChainedLeaf)
	assertNotExists(t, expiredOrphan)
}

func TestGCOffloadHistoryNativeSessionReferenceProtection(t *testing.T) {
	home := t.TempDir()
	isolateAppEnv(t, home)
	histDir := offloadHistoryDir(home)
	now := time.Now()
	expiredTime := now.Add(-40 * 24 * time.Hour)
	recentTime := now.Add(-24 * time.Hour)

	refByRecentClaude := filepath.Join(histDir, "offload-ref-claude.yaml")
	refByRecentPi := filepath.Join(histDir, "offload-ref-pi.yaml")
	refByOldSessionOnly := filepath.Join(histDir, "offload-ref-old-only.yaml")

	writeDatedFile(t, refByRecentClaude, []byte("id: claude-ref\n"), expiredTime)
	writeDatedFile(t, refByRecentPi, []byte("id: pi-ref\n"), expiredTime)
	writeDatedFile(t, refByOldSessionOnly, []byte("id: old-ref\n"), expiredTime)

	// Recent Claude session referencing refByRecentClaude.
	claudeSession := filepath.Join(home, ".claude", "projects", "-tmp-proj", "active.jsonl")
	writeDatedFile(t, claudeSession, []byte(`{"type":"user","message":{"role":"user","content":"Offloaded conversation history: `+refByRecentClaude+`"}}`+"\n"), recentTime)

	// Recent Pi session referencing refByRecentPi.
	piSession := filepath.Join(home, ".pi", "agent", "sessions", "--tmp-proj--", "active.jsonl")
	writeDatedFile(t, piSession, []byte(`{"type":"message","message":{"role":"user","content":"Offloaded conversation history: `+refByRecentPi+`"}}`+"\n"), recentTime)

	// Old Claude session (older than retention) referencing refByOldSessionOnly.
	oldClaudeSession := filepath.Join(home, ".claude", "projects", "-tmp-proj", "stale.jsonl")
	writeDatedFile(t, oldClaudeSession, []byte(`{"type":"user","message":{"role":"user","content":"Offloaded conversation history: `+refByOldSessionOnly+`"}}`+"\n"), expiredTime)

	if err := gcOffloadHistoryFiles(home, "", now, defaultOffloadRetention); err != nil {
		t.Fatalf("gcOffloadHistoryFiles: %v", err)
	}

	assertExists(t, refByRecentClaude)
	assertExists(t, refByRecentPi)
	assertNotExists(t, refByOldSessionOnly)
}

func TestGCOffloadHistoryFailSafeSkipsDeletionOnActiveSessionReadError(t *testing.T) {
	home := t.TempDir()
	isolateAppEnv(t, home)
	histDir := offloadHistoryDir(home)
	now := time.Now()
	expiredTime := now.Add(-45 * 24 * time.Hour)

	expiredOffload := filepath.Join(histDir, "offload-expired-safe.yaml")
	writeDatedFile(t, expiredOffload, []byte("id: safe\n"), expiredTime)

	// Corrupt recent agy DB causes FindReferencedFilenamesSince to return an error.
	corruptDB := filepath.Join(nativedirs.AgyAppDataDir(home), "conversations", "broken.db")
	writeDatedFile(t, corruptDB, []byte("corrupt sqlite"), now)

	err := gcOffloadHistoryFiles(home, "", now, defaultOffloadRetention)
	if err == nil {
		t.Fatal("expected GC error on unreadable active session DB, got nil")
	}
	// Fail-safe: expired candidate must NOT have been deleted.
	assertExists(t, expiredOffload)
}

func TestOffloadSessionHistoryEndToEndTriggersGCAndIgnoresGCErrors(t *testing.T) {
	home := t.TempDir()
	isolateAppEnv(t, home)
	histDir := offloadHistoryDir(home)
	now := time.Now()

	expiredOffload := filepath.Join(histDir, "offload-preexisting-expired.yaml")
	freshOffload := filepath.Join(histDir, "offload-preexisting-fresh.yaml")
	writeDatedFile(t, expiredOffload, []byte("id: expired\n"), now.Add(-45*24*time.Hour))
	writeDatedFile(t, freshOffload, []byte("id: fresh\n"), now.Add(-5*24*time.Hour))

	var stderr bytes.Buffer
	application := App{
		Sessions: sessions.Service{HomeDir: home},
		Stderr:   &stderr,
		debug:    true,
	}

	history := sessions.Session{
		ID:       "sess-1",
		Provider: "claude",
		Messages: []sessions.Message{
			{ID: "u1", Role: "user", Content: []sessions.ContentBlock{{Type: "text", Text: "hello"}}},
			{ID: "a1", ParentID: "u1", Role: "assistant", Content: []sessions.ContentBlock{{Type: "text", Text: "hi"}}},
		},
	}

	pointer, err := application.offloadSessionHistory(history)
	if err != nil {
		t.Fatalf("offloadSessionHistory: %v", err)
	}
	createdPath := offloadHistoryPath(pointer)
	if createdPath == "" {
		t.Fatalf("expected offload pointer message, got %+v", pointer)
	}

	assertExists(t, createdPath)
	assertExists(t, freshOffload)
	assertNotExists(t, expiredOffload)
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr output: %s", stderr.String())
	}

	// Verify GC errors are non-fatal and logged in debug mode.
	expired2 := filepath.Join(histDir, "offload-preexisting-expired-2.yaml")
	writeDatedFile(t, expired2, []byte("id: expired2\n"), now.Add(-45*24*time.Hour))
	corruptDB := filepath.Join(nativedirs.AgyAppDataDir(home), "conversations", "corrupt.db")
	writeDatedFile(t, corruptDB, []byte("corrupt"), now)

	pointer2, err := application.offloadSessionHistory(history)
	if err != nil {
		t.Fatalf("offloadSessionHistory must succeed even when GC errors: %v", err)
	}
	assertExists(t, offloadHistoryPath(pointer2))
	assertExists(t, expired2)
	if !strings.Contains(stderr.String(), "sm: offload history gc:") {
		t.Fatalf("expected debug GC error log on stderr, got %q", stderr.String())
	}
}

func TestGCOffloadHistorySkippedWhenSessionDirIsolated(t *testing.T) {
	home := t.TempDir()
	sessionDir := filepath.Join(t.TempDir(), "isolated-sessions")
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	isolateAppEnv(t, home)
	t.Setenv("SM_SESSION_DIR", sessionDir)
	if err := nativedirs.ApplyToProcess(nativedirs.Dirs{SessionDir: sessionDir}); err != nil {
		t.Fatalf("ApplyToProcess: %v", err)
	}
	t.Cleanup(func() {
		_ = nativedirs.ApplyToProcess(nativedirs.Dirs{})
	})

	histDir := offloadHistoryDir(home)
	now := time.Now()
	expiredOffload := filepath.Join(histDir, "offload-shared-expired.yaml")
	writeDatedFile(t, expiredOffload, []byte("id: shared-expired\n"), now.Add(-45*24*time.Hour))

	// Direct GC call must skip deletion under SM_SESSION_DIR.
	if err := gcOffloadHistoryFiles(home, "", now, defaultOffloadRetention); err != nil {
		t.Fatalf("gcOffloadHistoryFiles: %v", err)
	}
	assertExists(t, expiredOffload)

	// End-to-end offloadSessionHistory must also preserve the expired file under SM_SESSION_DIR.
	var stderr bytes.Buffer
	application := App{
		Sessions: sessions.Service{HomeDir: home},
		Stderr:   &stderr,
		debug:    true,
	}
	history := sessions.Session{
		ID:       "sess-isolated",
		Provider: "claude",
		Messages: []sessions.Message{
			{ID: "u1", Role: "user", Content: []sessions.ContentBlock{{Type: "text", Text: "hello"}}},
			{ID: "a1", ParentID: "u1", Role: "assistant", Content: []sessions.ContentBlock{{Type: "text", Text: "hi"}}},
		},
	}
	pointer, err := application.offloadSessionHistory(history)
	if err != nil {
		t.Fatalf("offloadSessionHistory: %v", err)
	}
	assertExists(t, offloadHistoryPath(pointer))
	assertExists(t, expiredOffload)
}

func TestGCOffloadHistoryWorksUnderConfigDirWhenCodexAuthMissing(t *testing.T) {
	home := t.TempDir()
	configDir := filepath.Join(t.TempDir(), "unified-config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	isolateAppEnv(t, home)
	t.Setenv("SM_CONFIG_DIR", configDir)
	if err := nativedirs.ApplyToProcess(nativedirs.Dirs{ConfigDir: configDir}); err != nil {
		t.Fatalf("ApplyToProcess: %v", err)
	}
	t.Cleanup(func() {
		_ = nativedirs.ApplyToProcess(nativedirs.Dirs{})
	})

	// Confirm the precondition: without ~/.codex/auth.json, nativedirs records a CachedError for codex.
	if nativedirs.CachedError("codex") == nil {
		t.Fatal("expected nativedirs.CachedError(\"codex\") != nil when ~/.codex/auth.json is absent")
	}

	histDir := offloadHistoryDir(home)
	now := time.Now()
	expiredTime := now.Add(-45 * 24 * time.Hour)

	expiredUnreferenced := filepath.Join(histDir, "offload-codex-unref.yaml")
	expiredReferenced := filepath.Join(histDir, "offload-codex-ref.yaml")
	writeDatedFile(t, expiredUnreferenced, []byte("id: unref\n"), expiredTime)
	writeDatedFile(t, expiredReferenced, []byte("id: ref\n"), expiredTime)

	// Recent native codex rollout referencing expiredReferenced.
	codexRollout := filepath.Join(home, ".codex", "sessions", "2026", "12", "01", "rollout-2026-12-01T00-00-00-id1.jsonl")
	writeDatedFile(t, codexRollout, []byte(`{"type":"response_item","payload":{"text":"`+expiredReferenced+`"}}`+"\n"), now.Add(-time.Hour))

	if err := gcOffloadHistoryFiles(home, "", now, defaultOffloadRetention); err != nil {
		t.Fatalf("gcOffloadHistoryFiles under SM_CONFIG_DIR failed: %v", err)
	}
	assertNotExists(t, expiredUnreferenced)
	assertExists(t, expiredReferenced)
}
