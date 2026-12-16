//go:build !windows

package drivers

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhcz/sessionman/internal/runtime"
)

func TestPiSDKLoginUsesSelectedNodeAndSDK(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	dist := filepath.Join(root, "dist", "bundle")
	for _, dir := range []string{bin, dist} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", root)
	t.Setenv("PATH", bin)
	t.Setenv("SM_CLI_INSTALL_ROOT", "")
	t.Setenv("XDG_DATA_HOME", root)
	cli := filepath.Join(dist, "cli.js")
	sdk := filepath.Join(root, "dist", "index.js")
	for path, body := range map[string]string{cli: "#!/usr/bin/env node\n", sdk: "", filepath.Join(bin, "node"): "#!/bin/sh\necho 1.9.1\n"} {
		if err := os.WriteFile(path, []byte(body), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(cli, filepath.Join(bin, "pi")); err != nil {
		t.Fatal(err)
	}
	sdk, err := filepath.EvalSymlinks(sdk)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	runner := stubAuthRunner{fn: func(_ context.Context, p runtime.CommandPlan, o runtime.ExecuteOptions) (runtime.CommandResult, error) {
		called = true
		if p.Executable != filepath.Join(bin, "node") || p.Env["SM_PI_SDK"] != sdk || !strings.Contains(p.Args[2], "process.env.SM_PI_SDK") || !o.SkipNativeDirs {
			t.Fatal("inconsistent SDK login command or environment")
		}
		return runtime.CommandResult{}, nil
	}}
	if _, err := (PiSDKAuth{}).Login(t.Context(), runner, runtime.ExecuteOptions{Stdout: &bytes.Buffer{}}); err != nil || !called {
		t.Fatalf("login: %v", err)
	}
}

func TestStandalonePiUsesNativeProviderCheck(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", root)
	t.Setenv("SM_NATIVE_PI_CODING_AGENT_DIR", "set:"+root)
	if err := os.WriteFile(filepath.Join(root, "models.json"), []byte(`{"providers":{"custom":{}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	runner := stubAuthRunner{fn: func(_ context.Context, p runtime.CommandPlan, o runtime.ExecuteOptions) (runtime.CommandResult, error) {
		if !o.SkipNativeDirs || strings.Join(p.Args[:3], " ") != "auth check --provider" {
			t.Fatal(p)
		}
		raw := `{"status":"not_ready","reason":"provider_not_found"}`
		if p.Args[3] == "custom" {
			raw = `{"status":"ready","authType":"api_key"}`
		}
		return runtime.CommandResult{Stdout: raw}, nil
	}}
	st, err := standalonePiAuth(t.Context(), runner, "pi")
	if err != nil || len(st.Providers) != 1 || st.Providers[0].ID != "custom" {
		t.Fatalf("status=%v err=%v", st, err)
	}
}
