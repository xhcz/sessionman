package subagents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhcz/sessionman/internal/presets"
)

func TestPresetCatalogIncludesOptimalContextTokens(t *testing.T) {
	home := t.TempDir()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\necho 1.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SM_CLI_INSTALL_ROOT", "")

	custom := 40000
	disabled := 0
	for _, p := range []presets.Preset{
		{Name: "p-default", Description: "Default", Agent: "claude", Model: "sonnet"},
		{Name: "p-custom", Description: "Custom", Agent: "claude", Model: "sonnet", OptimalContextTokens: &custom},
		{Name: "p-disabled", Description: "Disabled", Agent: "claude", Model: "sonnet", OptimalContextTokens: &disabled},
	} {
		if err := presets.Create(home, p); err != nil {
			t.Fatalf("presets.Create(%s) error: %v", p.Name, err)
		}
	}

	catalog, models := PresetCatalog(home)
	if len(models) != 3 {
		t.Fatalf("callable models = %v, want 3", models)
	}
	for _, want := range []string{
		"- p-default:",
		"optimal_context_tokens=25000",
		"- p-custom:",
		"optimal_context_tokens=40000",
		"- p-disabled:",
		"optimal_context_tokens=0",
	} {
		if !strings.Contains(catalog, want) {
			t.Fatalf("PresetCatalog missing %q:\n%s", want, catalog)
		}
	}
}
