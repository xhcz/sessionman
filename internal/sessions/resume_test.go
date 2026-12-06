package sessions

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWritePiSessionFileAtCreatesParentsAndRoundTrips(t *testing.T) {
	root := t.TempDir()
	targetPath := filepath.Join(root, "subagents", "worker-1", "session.jsonl")
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

	detail := Session{
		ID:        "old-session-id",
		Provider:  "pi",
		Workspace: "/tmp/project",
		StartedAt: now.Format(time.RFC3339Nano),
		Messages: []Message{
			{
				ID:        "u1",
				Role:      "user",
				Content:   []ContentBlock{{Type: "text", Text: "hello pi subagent"}},
				Timestamp: now.Add(time.Second).Format(time.RFC3339Nano),
			},
			{
				ID:        "a1",
				ParentID:  "u1",
				Role:      "assistant",
				Content:   []ContentBlock{{Type: "text", Text: "hello back"}},
				Timestamp: now.Add(2 * time.Second).Format(time.RFC3339Nano),
			},
		},
	}

	newID, err := WritePiSessionFileAt(detail, targetPath)
	if err != nil {
		t.Fatalf("WritePiSessionFileAt: %v", err)
	}
	if newID == "" || newID == detail.ID {
		t.Fatalf("newID = %q, want fresh UUID distinct from %q", newID, detail.ID)
	}

	// Verify no leftover temp files in destination directory.
	entries, err := os.ReadDir(filepath.Dir(targetPath))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "session.jsonl" {
		t.Fatalf("unexpected directory entries: %v", entries)
	}

	// Parse written JSONL via Service.Read and verify round-trip.
	svc := Service{HomeDir: root}
	parsed, err := svc.Read(Summary{ID: newID, Agent: "pi", Source: targetPath})
	if err != nil {
		t.Fatalf("Read written Pi session: %v", err)
	}
	if parsed.ID != newID {
		t.Fatalf("parsed.ID = %q, want %q", parsed.ID, newID)
	}
	if parsed.Workspace != "/tmp/project" {
		t.Fatalf("parsed.Workspace = %q, want /tmp/project", parsed.Workspace)
	}
	if len(parsed.Messages) != 2 {
		t.Fatalf("parsed messages = %d, want 2", len(parsed.Messages))
	}
	if got := MessageText(parsed.Messages[0]); got != "hello pi subagent" {
		t.Fatalf("msg[0] = %q, want hello pi subagent", got)
	}
	if got := MessageText(parsed.Messages[1]); got != "hello back" {
		t.Fatalf("msg[1] = %q, want hello back", got)
	}

	// Overwriting an existing file atomically replaces it with a new UUID and updated messages.
	detail.Messages = append(detail.Messages, Message{
		ID:        "u2",
		ParentID:  "a1",
		Role:      "user",
		Content:   []ContentBlock{{Type: "text", Text: "second turn"}},
		Timestamp: now.Add(3 * time.Second).Format(time.RFC3339Nano),
	})
	newID2, err := WritePiSessionFileAt(detail, targetPath)
	if err != nil {
		t.Fatalf("WritePiSessionFileAt overwrite: %v", err)
	}
	if newID2 == "" || newID2 == newID {
		t.Fatalf("newID2 = %q, want fresh UUID distinct from %q", newID2, newID)
	}
	parsed2, err := svc.Read(Summary{ID: newID2, Agent: "pi", Source: targetPath})
	if err != nil {
		t.Fatalf("Read overwritten Pi session: %v", err)
	}
	if parsed2.ID != newID2 || len(parsed2.Messages) != 3 {
		t.Fatalf("overwritten session: id=%q msgs=%d, want id=%q msgs=3", parsed2.ID, len(parsed2.Messages), newID2)
	}

	// Reject empty path.
	if _, err := WritePiSessionFileAt(detail, "   "); err == nil {
		t.Fatal("expected error for empty path")
	}
}
