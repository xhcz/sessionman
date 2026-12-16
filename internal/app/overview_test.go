//go:build !windows

package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xhcz/sessionman/internal/drivers"
	"github.com/xhcz/sessionman/internal/runtime"
)

func TestOverviewIsolatesTimeoutAndCatalogFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", dir)
	t.Setenv("SM_CLI_INSTALL_ROOT", "")
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	scripts := map[string]string{
		"claude": "exec /bin/sleep 20",
		"agy":    `if [ "$1" = login ]; then echo 'Signed in as test (Google OAuth).'; else echo 'catalog unavailable' >&2;exit 1;fi`,
		"codex":  `echo 'Not logged in' >&2;exit 1`,
	}
	for agent, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, agent), []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then echo 1.0.0; exit; fi\n"+body), 0755); err != nil {
			t.Fatal(err)
		}
	}
	a := App{Registry: drivers.NewRegistry(), Runner: runtime.ExecRunner{}}
	start := time.Now()
	r := a.collectOverview(t.Context(), false, 500*time.Millisecond)
	if time.Since(start) > 4*time.Second {
		t.Fatal("one stuck child blocked other agents")
	}
	rows := map[string]agentOverview{}
	for _, v := range r.Agents {
		rows[v.ID] = v
	}
	if v := rows["claude"]; v.ErrorStage != "auth" || !strings.Contains(v.Error, "deadline exceeded") {
		t.Fatalf("claude: %+v", v)
	}
	if v := rows["agy"]; v.Auth != "logged_in" || v.Status == overviewReady || v.ErrorStage != "models" || !strings.Contains(v.Models.Error, "catalog unavailable") {
		t.Fatalf("agy: %+v", v)
	}
	if v := rows["codex"]; v.Status != overviewNotLoggedIn || v.Version != "1.0.0" {
		t.Fatalf("codex: %+v", v)
	}
}
