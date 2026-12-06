package clibin

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestFallbackPathsWindowsAndUnix(t *testing.T) {
	t.Setenv("HOME", "/tmp/home")
	t.Setenv("USERPROFILE", `C:\Users\alice`)
	t.Setenv("LOCALAPPDATA", `C:\Users\alice\AppData\Local`)
	t.Setenv("APPDATA", `C:\Users\alice\AppData\Roaming`)

	for _, tc := range []struct {
		agent, goos string
		want        []string
	}{
		{"claude", "darwin", []string{"/tmp/home/.local/bin/claude", "/tmp/home/.claude/bin/claude", "/tmp/home/.claude/local/claude"}},
		{"claude", "linux", []string{"/tmp/home/.local/bin/claude", "/tmp/home/.claude/bin/claude", "/tmp/home/.claude/local/claude"}},
		{"agy", "darwin", []string{"/tmp/home/.local/bin/agy", "/tmp/home/.antigravity/antigravity/bin/agy"}},
		{"agy", "linux", []string{"/tmp/home/.local/bin/agy", "/tmp/home/.antigravity/antigravity/bin/agy"}},
		{"codex", "darwin", []string{"/tmp/home/.local/bin/codex"}},
		{"pi", "linux", []string{"/tmp/home/.local/bin/pi"}},
	} {
		got := fallbackPaths(tc.agent, tc.goos)
		want := make([]string, len(tc.want))
		for i, path := range tc.want {
			want[i] = filepath.FromSlash(path)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("fallbackPaths(%s, %s) = %#v, want %#v", tc.agent, tc.goos, got, want)
		}
	}

	codexWin := fallbackPaths("codex", "windows")
	wantCodex := filepath.Join(`C:\Users\alice\AppData\Local`, "Programs", "OpenAI", "Codex", "bin", "codex.exe")
	foundCodex := false
	for _, p := range codexWin {
		if p == wantCodex {
			foundCodex = true
		}
	}
	if !foundCodex {
		t.Fatalf("expected %q in windows codex fallback paths %#v", wantCodex, codexWin)
	}

	piWin := fallbackPaths("pi", "windows")
	wantPi := filepath.Join(`C:\Users\alice\AppData\Local`, "sessionman", "node", "pi.cmd")
	foundPi := false
	for _, p := range piWin {
		if p == wantPi {
			foundPi = true
		}
	}
	if !foundPi {
		t.Fatalf("expected %q in windows pi fallback paths %#v", wantPi, piWin)
	}
}

func TestResolveFallsBackToLocalBinWhenMissingFromPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable bit test")
	}
	home := t.TempDir()
	localBin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(localBin, 0755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(localBin, "claude")
	if err := os.WriteFile(target, []byte("#!/bin/sh\necho 2.1.0\n"), 0755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("SM_CLI_INSTALL_ROOT", "")

	cand, err := Resolve(context.Background(), "claude", "", nil)
	if err != nil {
		t.Fatalf("Resolve returned error: %v", err)
	}
	if cand.Path != target {
		t.Fatalf("expected %q, got %q", target, cand.Path)
	}

	if _, err := Resolve(context.Background(), "codex", "", nil); err == nil {
		t.Fatalf("expected error for missing codex")
	}
}

func TestResolveFallsBackToAgentInstallDirs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable bit test")
	}
	for _, tc := range []struct {
		agent string
		dir   []string
	}{
		{"claude", []string{".claude", "bin"}},
		{"claude", []string{".claude", "local"}},
		{"agy", []string{".antigravity", "antigravity", "bin"}},
	} {
		home := t.TempDir()
		dir := filepath.Join(append([]string{home}, tc.dir...)...)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dir, tc.agent)
		if err := os.WriteFile(target, []byte("#!/bin/sh\necho 1.0.0\n"), 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		t.Setenv("PATH", t.TempDir())
		t.Setenv("SM_CLI_INSTALL_ROOT", "")
		cand, err := Resolve(context.Background(), tc.agent, "", nil)
		if err != nil {
			t.Fatalf("Resolve(%s) in %v: %v", tc.agent, tc.dir, err)
		}
		if cand.Path != target {
			t.Fatalf("Resolve(%s) = %q, want %q", tc.agent, cand.Path, target)
		}
	}
}
