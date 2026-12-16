package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestRedirectedWindowsProfile(t *testing.T) {
	root := t.TempDir()
	t.Setenv("USERPROFILE", root)
	t.Setenv("codex_home", "")
	cmd := new(exec.Cmd)
	if err := setCommandEnvironment(cmd, CommandPlan{Agent: "codex"}); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, ".codex")
	if !slices.Contains(cmd.Env, "CODEX_HOME="+home) {
		t.Fatal("missing redirected Codex home")
	}
	if info, err := os.Stat(home); err != nil || !info.IsDir() {
		t.Fatalf("Codex home: %v", err)
	}
	explicit := filepath.Join(root, "custom")
	t.Setenv("codex_home", explicit)
	if err := setCommandEnvironment(cmd, CommandPlan{Agent: "codex"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cmd.Env, "CODEX_HOME="+explicit) || slices.Contains(cmd.Env, "CODEX_HOME="+home) {
		t.Fatal("lost explicit Codex home")
	}
}
