package clibin

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/xhcz/sessionman/internal/fslink"
)

func TestResolveWindowsGUIPaths(t *testing.T) {
	root := filepath.Join(t.TempDir(), "测试 profile")
	local := filepath.Join(root, "Local")
	roaming := filepath.Join(root, "Roaming")
	programs := filepath.Join(root, "Program Files")
	t.Setenv("USERPROFILE", root)
	t.Setenv("LOCALAPPDATA", local)
	t.Setenv("APPDATA", roaming)
	t.Setenv("ProgramFiles", programs)
	t.Setenv("PATH", filepath.Join(os.Getenv("SystemRoot"), "System32"))
	t.Setenv("SM_CLI_INSTALL_ROOT", "")
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Exercise both the real .cmd launcher and Node discovery off PATH.
	shim := filepath.Join(roaming, "npm", "codex.cmd")
	write(shim, "@echo off\r\nwhere.exe /q node.exe || exit /b 1\r\necho codex-cli 1.2.3\r\n")
	write(filepath.Join(programs, "nodejs", "node.exe"), "")
	c, err := Resolve(t.Context(), "codex", "", nil)
	if err != nil || c.Path != shim || c.Version != "codex-cli 1.2.3" {
		t.Fatalf("resolve shim: %+v, %v", c, err)
	}
	agy := filepath.Join(local, "agy", "bin", "agy.exe")
	write(agy, "")
	if paths := candidates("agy", ""); len(paths) != 1 || paths[0] != agy {
		t.Fatalf("AGY paths %v", paths)
	}

	target := filepath.Join(root, "version")
	write(filepath.Join(target, "bin", "pi.exe"), "")
	link := ActiveDir(UserInstallRoot(), "pi")
	if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
		t.Fatal(err)
	}
	if err := fslink.Create(target, link); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(link, "bin", "pi.exe")
	if paths := candidates("pi", ""); len(paths) == 0 || paths[0] != want {
		t.Fatalf("junction candidate %q missing from %v", want, paths)
	}
}
