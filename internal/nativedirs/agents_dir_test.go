package nativedirs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAgentsDirOverride(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	hostAgents := filepath.Join(home, ".agents", "skills", "host-only")
	customAgents := filepath.Join(tmp, "custom-agents")
	customSkill := filepath.Join(customAgents, "skills", "bundled-skill")
	configDir := filepath.Join(tmp, "config")
	sessionDir := filepath.Join(tmp, "session")

	for _, dir := range []string{hostAgents, customSkill, configDir, sessionDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(customAgents, "mcp_config.json"), []byte(`{"mcpServers":{"demo":{"command":"echo","args":["hi"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home)
	dirs := Dirs{
		SessionDir: sessionDir,
		ConfigDir:  configDir,
		AgentsDir:  customAgents,
	}

	ad, err := Resolve("claude", dirs)
	if err != nil {
		t.Fatalf("Resolve(claude) error: %v", err)
	}

	var hasBundled, hasHost bool
	wantLink := filepath.Join(sessionDir, "claude", "skills", "bundled-skill")
	hostLink := filepath.Join(sessionDir, "claude", "skills", "host-only")
	for _, s := range ad.Symlinks {
		if s.Link == wantLink && s.Target == customSkill {
			hasBundled = true
		}
		if s.Link == hostLink {
			hasHost = true
		}
	}
	if !hasBundled {
		t.Fatalf("expected symlink %s -> %s, got %+v", wantLink, customSkill, ad.Symlinks)
	}
	if hasHost {
		t.Fatalf("host ~/.agents skill should not be mounted when SM_AGENTS_DIR is set")
	}

	var hasMCP bool
	for i := 0; i+1 < len(ad.Args); i++ {
		if ad.Args[i] == "--mcp-config" && ad.Args[i+1] == filepath.Join(sessionDir, "claude", "sessionman-mcp.json") {
			hasMCP = true
		}
	}
	if !hasMCP {
		t.Fatalf("expected --mcp-config from SM_AGENTS_DIR, got args %v", ad.Args)
	}
}

func TestAgentsDirValidation(t *testing.T) {
	if err := ApplyToProcess(Dirs{AgentsDir: "relative/path"}); err == nil {
		t.Fatal("expected error for relative SM_AGENTS_DIR")
	}
}
