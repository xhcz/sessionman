package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteAgySessionFileWithMinimumMetadata(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	appDataDir := filepath.Join(home, ".gemini", "antigravity")
	ws := t.TempDir()

	// Even when mcp_config.json exists on disk, IncludeMCP=false must omit MCP tools.
	cfgDir := filepath.Join(home, ".gemini", "config")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "mcp_config.json"), []byte(`{"mcpServers":{"sessionman":{"command":"sm","args":["mcp","serve"]}}}`), 0o600); err != nil {
		t.Fatalf("write mcp_config.json: %v", err)
	}

	id, err := WriteAgySessionFileWithOptions(Session{
		Workspace: ws,
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		Messages: []Message{{
			Role:    "user",
			Content: []ContentBlock{{Type: "text", Text: "hello"}},
		}},
	}, appDataDir, AgySessionOptions{Minimum: true})
	if err != nil {
		t.Fatalf("WriteAgySessionFileWithOptions: %v", err)
	}

	db, err := agyOpen(filepath.Join(appDataDir, "conversations", id+".db"), true)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	var blob []byte
	if err := db.QueryRow(`SELECT data FROM trajectory_metadata_blob WHERE id='main'`).Scan(&blob); err != nil {
		t.Fatalf("read trajectory_metadata_blob: %v", err)
	}
	if strings.Contains(string(blob), "call_mcp_tool") {
		t.Fatalf("expected MCP tools to be omitted when IncludeMCP=false")
	}

	idWithMCP, err := WriteAgySessionFileWithOptions(Session{
		Workspace: ws,
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		Messages: []Message{{
			Role:    "user",
			Content: []ContentBlock{{Type: "text", Text: "hello"}},
		}},
	}, appDataDir, AgySessionOptions{Minimum: true, IncludeMCP: true})
	if err != nil {
		t.Fatalf("WriteAgySessionFileWithOptions(IncludeMCP=true): %v", err)
	}
	dbMCP, err := agyOpen(filepath.Join(appDataDir, "conversations", idWithMCP+".db"), true)
	if err != nil {
		t.Fatalf("open mcp db: %v", err)
	}
	defer dbMCP.Close()
	var blobMCP []byte
	if err := dbMCP.QueryRow(`SELECT data FROM trajectory_metadata_blob WHERE id='main'`).Scan(&blobMCP); err != nil {
		t.Fatalf("read trajectory_metadata_blob (mcp): %v", err)
	}
	if !strings.Contains(string(blobMCP), "call_mcp_tool") {
		t.Fatalf("expected call_mcp_tool when IncludeMCP=true")
	}
	meta, err := agyDecode(blob)
	if err != nil {
		t.Fatalf("decode trajectory_metadata_blob: %v", err)
	}
	if got := meta.integer(25); got != 1 {
		t.Fatalf("f25 = %d, want 1", got)
	}
	f4, err := agyDecode(meta.bytes(4))
	if err != nil {
		t.Fatalf("decode f4: %v", err)
	}
	if got := f4.text(1); got != "sessionman-minimum" {
		t.Fatalf("f4.f1 = %q, want sessionman-minimum", got)
	}
	f10, err := agyDecode(meta.bytes(10))
	if err != nil {
		t.Fatalf("decode f10: %v", err)
	}
	f17, err := agyDecode(f10.bytes(17))
	if err != nil {
		t.Fatalf("decode f10.f17: %v", err)
	}
	if got := f17.text(16); !strings.HasSuffix(got, "/config/agents/sessionman-minimum.md") {
		t.Fatalf("f10.f17.f16 = %q, want .../config/agents/sessionman-minimum.md", got)
	}

	sdb, err := agyOpen(filepath.Join(appDataDir, "conversation_summaries.db"), true)
	if err != nil {
		t.Fatalf("open summaries db: %v", err)
	}
	defer sdb.Close()
	var agentName string
	if err := sdb.QueryRow(`SELECT agent_name FROM conversation_summaries WHERE conversation_id=?`, id).Scan(&agentName); err != nil {
		t.Fatalf("read summary agent_name: %v", err)
	}
	if agentName != "sessionman-minimum" {
		t.Fatalf("agent_name = %q, want sessionman-minimum", agentName)
	}
}
