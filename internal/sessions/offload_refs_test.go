package sessions

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xhcz/sessionman/internal/nativedirs"
)

func isolateSessionEnv(t *testing.T, home string) {
	t.Helper()
	for _, name := range nativedirs.IsolatedEnvNames() {
		t.Setenv(name, "")
	}
	t.Setenv("HOME", home)
	if err := nativedirs.ApplyToProcess(nativedirs.Dirs{}); err != nil {
		t.Fatalf("reset nativedirs: %v", err)
	}
}

func TestFindReferencedFilenamesSinceMissingRoots(t *testing.T) {
	home := t.TempDir()
	isolateSessionEnv(t, home)

	found, err := FindReferencedFilenamesSince(home, []string{"offload-123.yaml"}, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("FindReferencedFilenamesSince: %v", err)
	}
	if len(found) != 0 {
		t.Fatalf("found = %v, want empty", found)
	}
}

func TestFindReferencedFilenamesSinceJSONLAndChunkBoundary(t *testing.T) {
	home := t.TempDir()
	isolateSessionEnv(t, home)
	now := time.Now()
	since := now.Add(-30 * 24 * time.Hour)

	// 1. Recent Claude session with target straddling the 64KB chunk boundary.
	claudeDir := filepath.Join(home, ".claude", "projects", "-tmp-work")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	boundaryTarget := "offload-boundary-12345.yaml"
	padding := bytes.Repeat([]byte("a"), offloadRefScanChunkSize-10)
	claudeContent := append(padding, []byte(boundaryTarget+"\n")...)
	claudePath := filepath.Join(claudeDir, "s1.jsonl")
	if err := os.WriteFile(claudePath, claudeContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(claudePath, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	// 2. Recent Pi session referencing another target.
	piDir := filepath.Join(home, ".pi", "agent", "sessions", "--tmp-work--")
	if err := os.MkdirAll(piDir, 0o700); err != nil {
		t.Fatal(err)
	}
	piTarget := "offload-pi-999.yaml"
	piPath := filepath.Join(piDir, "p1.jsonl")
	if err := os.WriteFile(piPath, []byte(`{"type":"message","message":{"role":"user","content":"Offloaded conversation history: /tmp/`+piTarget+`"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(piPath, now.Add(-2*time.Hour), now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	// 3. Recent Codex session referencing a third target.
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "01")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	codexTarget := "offload-codex-777.yaml"
	codexPath := filepath.Join(codexDir, "rollout-2026-12-01T00-00-00-abc.jsonl")
	if err := os.WriteFile(codexPath, []byte(`{"type":"response_item","payload":{"text":"`+codexTarget+`"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(codexPath, now.Add(-3*time.Hour), now.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}

	// 4. Old Claude session (before since) referencing an expired target that must NOT be reported.
	oldTarget := "offload-old-only.yaml"
	oldClaudePath := filepath.Join(claudeDir, "old.jsonl")
	if err := os.WriteFile(oldClaudePath, []byte(`{"text":"`+oldTarget+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := since.Add(-24 * time.Hour)
	if err := os.Chtimes(oldClaudePath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	found, err := FindReferencedFilenamesSince(home, []string{
		boundaryTarget,
		piTarget,
		codexTarget,
		oldTarget,
		"offload-unreferenced.yaml",
	}, since)
	if err != nil {
		t.Fatalf("FindReferencedFilenamesSince: %v", err)
	}

	for _, want := range []string{boundaryTarget, piTarget, codexTarget} {
		if !found[want] {
			t.Errorf("expected %q to be found, got %v", want, found)
		}
	}
	for _, unwanted := range []string{oldTarget, "offload-unreferenced.yaml"} {
		if found[unwanted] {
			t.Errorf("expected %q NOT to be found, got %v", unwanted, found)
		}
	}
}

func TestFindReferencedFilenamesSinceAgySQLiteAndWAL(t *testing.T) {
	home := t.TempDir()
	isolateSessionEnv(t, home)
	now := time.Now()
	since := now.Add(-30 * 24 * time.Hour)

	appDataDir := nativedirs.AgyAppDataDir(home)
	agyTarget := "offload-agy-555.yaml"
	detail := Session{
		Provider:  "agy",
		Workspace: home,
		StartedAt: now.UTC().Format(time.RFC3339Nano),
		Messages: []Message{
			{
				ID:        "m1",
				Role:      "user",
				Content:   []ContentBlock{{Type: "text", Text: "Offloaded conversation history: /home/u/.local/state/sessionman/history/" + agyTarget + " — 10 lines, 2 turns — read it when earlier context is needed."}},
				Timestamp: now.UTC().Format(time.RFC3339Nano),
			},
			{
				ID:        "m2",
				ParentID:  "m1",
				Role:      "assistant",
				Content:   []ContentBlock{{Type: "text", Text: "Understood."}},
				Timestamp: now.UTC().Format(time.RFC3339Nano),
			},
		},
	}
	id, err := WriteAgySessionFile(detail, appDataDir)
	if err != nil {
		t.Fatalf("WriteAgySessionFile: %v", err)
	}
	dbPath := filepath.Join(appDataDir, "conversations", id+".db")

	// Recent DB finds the reference.
	found, err := FindReferencedFilenamesSince(home, []string{agyTarget, "offload-missing.yaml"}, since)
	if err != nil {
		t.Fatalf("FindReferencedFilenamesSince (recent agy): %v", err)
	}
	if !found[agyTarget] || found["offload-missing.yaml"] {
		t.Fatalf("found = %v, want only %q", found, agyTarget)
	}

	// Age the .db past since -> skipped.
	oldTime := since.Add(-48 * time.Hour)
	if err := os.Chtimes(dbPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	found, err = FindReferencedFilenamesSince(home, []string{agyTarget}, since)
	if err != nil {
		t.Fatalf("FindReferencedFilenamesSince (aged agy): %v", err)
	}
	if found[agyTarget] {
		t.Fatalf("expected aged agy DB to be skipped, got %v", found)
	}

	// Touch a recent .db-wal alongside the aged .db -> scanned again!
	walPath := dbPath + "-wal"
	if err := os.WriteFile(walPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(walPath, now, now); err != nil {
		t.Fatal(err)
	}
	found, err = FindReferencedFilenamesSince(home, []string{agyTarget}, since)
	if err != nil {
		t.Fatalf("FindReferencedFilenamesSince (recent wal): %v", err)
	}
	if !found[agyTarget] {
		t.Fatalf("expected agy DB with recent -wal to be scanned, got %v", found)
	}
}

func TestFindReferencedFilenamesSinceAgyFailSafeOnCorruptDB(t *testing.T) {
	home := t.TempDir()
	isolateSessionEnv(t, home)
	now := time.Now()
	since := now.Add(-30 * 24 * time.Hour)

	convDir := filepath.Join(nativedirs.AgyAppDataDir(home), "conversations")
	if err := os.MkdirAll(convDir, 0o700); err != nil {
		t.Fatal(err)
	}
	corruptDB := filepath.Join(convDir, "corrupt.db")
	if err := os.WriteFile(corruptDB, []byte("not a valid sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := FindReferencedFilenamesSince(home, []string{"offload-target.yaml"}, since)
	if err == nil {
		t.Fatal("expected error when scanning corrupt recent agy DB, got nil")
	}
	if !strings.Contains(err.Error(), "scan agy session") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestFindReferencedFilenamesSinceUnderConfigDirWithCodexCachedError(t *testing.T) {
	home := t.TempDir()
	configDir := filepath.Join(t.TempDir(), "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	isolateSessionEnv(t, home)
	t.Setenv("SM_CONFIG_DIR", configDir)
	if err := nativedirs.ApplyToProcess(nativedirs.Dirs{ConfigDir: configDir}); err != nil {
		t.Fatalf("ApplyToProcess: %v", err)
	}
	t.Cleanup(func() {
		_ = nativedirs.ApplyToProcess(nativedirs.Dirs{})
	})

	if nativedirs.CachedError("codex") == nil {
		t.Fatal("expected CachedError(\"codex\") != nil when ~/.codex/auth.json is absent")
	}

	now := time.Now()
	since := now.Add(-30 * 24 * time.Hour)
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "01")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := "offload-codex-native.yaml"
	codexPath := filepath.Join(codexDir, "rollout-2026-12-01T00-00-00-xyz.jsonl")
	if err := os.WriteFile(codexPath, []byte(`{"text":"`+target+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	found, err := FindReferencedFilenamesSince(home, []string{target, "offload-none.yaml"}, since)
	if err != nil {
		t.Fatalf("FindReferencedFilenamesSince under SM_CONFIG_DIR: %v", err)
	}
	if !found[target] || found["offload-none.yaml"] {
		t.Fatalf("found = %v, want only %q", found, target)
	}
}

func TestFindReferencedFilenamesSincePiSubagents(t *testing.T) {
	home := t.TempDir()
	isolateSessionEnv(t, home)
	now := time.Now()
	since := now.Add(-30 * 24 * time.Hour)

	activeTarget := "offload-pi-subagent-active.yaml"
	staleTarget := "offload-pi-subagent-stale.yaml"

	// Recent Pi ExternalSubagent session under ~/.local/state/sessionman/subagents/<id>/*.jsonl.
	activeDir := filepath.Join(home, ".local", "state", "sessionman", "subagents", "worker-1")
	if err := os.MkdirAll(activeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	activePath := filepath.Join(activeDir, "session.jsonl")
	if err := os.WriteFile(activePath, []byte(`{"type":"message","message":{"role":"user","content":"Offloaded conversation history: /tmp/`+activeTarget+`"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(activePath, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Stale Pi ExternalSubagent session (older than since) must be ignored.
	staleDir := filepath.Join(home, ".local", "state", "sessionman", "subagents", "worker-old")
	if err := os.MkdirAll(staleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stalePath := filepath.Join(staleDir, "session.jsonl")
	if err := os.WriteFile(stalePath, []byte(`{"type":"message","message":{"role":"user","content":"`+staleTarget+`"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := since.Add(-48 * time.Hour)
	if err := os.Chtimes(stalePath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	found, err := FindReferencedFilenamesSince(home, []string{activeTarget, staleTarget, "offload-missing.yaml"}, since)
	if err != nil {
		t.Fatalf("FindReferencedFilenamesSince: %v", err)
	}
	if !found[activeTarget] {
		t.Fatalf("expected %q to be found in Pi subagent session, got %v", activeTarget, found)
	}
	if found[staleTarget] {
		t.Fatalf("expected stale Pi subagent ref %q NOT to be found, got %v", staleTarget, found)
	}
	if found["offload-missing.yaml"] {
		t.Fatalf("expected unreferenced target NOT to be found, got %v", found)
	}
}
