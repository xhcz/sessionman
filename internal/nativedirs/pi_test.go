package nativedirs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolvePiConfigDirLinksModelsFromNative(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	native := filepath.Join(home, ".pi", "agent")
	configDir := filepath.Join(tmp, "config")
	for _, dir := range []string{filepath.Join(native, "skills"), filepath.Join(configDir, "pi")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"auth.json", "models.json", "AGENTS.md", "settings.json"} {
		if err := os.WriteFile(filepath.Join(native, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "pi", "AGENTS.md"), []byte("C"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv(nativePrefix+"PI_CODING_AGENT_DIR", "")

	ad, err := Resolve("pi", Dirs{ConfigDir: configDir})
	if err != nil {
		t.Fatalf("Resolve(pi): %v", err)
	}
	if err := Prepare(ad); err != nil {
		t.Fatalf("Prepare(pi): %v", err)
	}
	shadow := ad.Env["PI_CODING_AGENT_DIR"]
	if shadow != ad.Shadow || filepath.Dir(filepath.Dir(shadow)) != shadowRoot() {
		t.Fatalf("PI_CODING_AGENT_DIR = %q, want shadow %q under %q", shadow, ad.Shadow, shadowRoot())
	}

	for _, name := range []string{"auth.json", "models.json"} {
		got, err := os.Readlink(filepath.Join(shadow, name))
		if err != nil {
			t.Fatalf("readlink %s: %v", name, err)
		}
		if want := filepath.Join(native, name); got != want {
			t.Fatalf("%s -> %q, want native %q", name, got, want)
		}
	}
	for _, name := range []string{"AGENTS.md", "skills", "settings.json"} {
		got, err := os.Readlink(filepath.Join(shadow, name))
		if err != nil {
			t.Fatalf("readlink %s: %v", name, err)
		}
		if want := filepath.Join(configDir, "pi", name); got != want {
			t.Fatalf("%s -> %q, want %q (not native)", name, got, want)
		}
	}
}
