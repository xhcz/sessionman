//go:build !windows

package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostAuthEnvironmentLeavesExecutionIsolated(t *testing.T) {
	t.Setenv("SM_NATIVE_CLAUDE_CONFIG_DIR", "set:/host/config")
	t.Setenv("SM_NATIVE_CLAUDE_SECURESTORAGE_CONFIG_DIR", "set:")
	t.Setenv("CLAUDE_CONFIG_DIR", "/isolated")
	t.Setenv("CLAUDE_SECURESTORAGE_CONFIG_DIR", "/isolated")
	plan := CommandPlan{Agent: "claude", Executable: "/bin/sh", Args: []string{"-c", `echo "$CLAUDE_CONFIG_DIR:${CLAUDE_SECURESTORAGE_CONFIG_DIR-unset}"`}}
	for _, tc := range []struct {
		host bool
		want string
	}{{true, "/host/config:"}, {false, "/isolated:/isolated"}} {
		got, err := (ExecRunner{}).Execute(t.Context(), plan, ExecuteOptions{SkipNativeDirs: tc.host})
		if err != nil || strings.TrimSpace(got.Stdout) != tc.want {
			t.Fatalf("host=%v: %v %v", tc.host, got, err)
		}
	}
	t.Setenv("SM_NATIVE_CLAUDE_CONFIG_DIR", "unset")
	got, err := (ExecRunner{}).Execute(t.Context(), plan, ExecuteOptions{SkipNativeDirs: true})
	if err != nil || strings.TrimSpace(got.Stdout) != ":" {
		t.Fatalf("unset: %v %v", got, err)
	}
}

func TestPiStreamUsesVersionProbeNode(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SM_CLI_INSTALL_ROOT", "")
	prefix := filepath.Join(os.Getenv("HOME"), ".local", "bin")
	if err := os.MkdirAll(prefix, 0755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"pi": "#!/usr/bin/env node\n", "node": "#!/bin/sh\ncase \"$2\" in --version) echo 1.9.1;; *) echo paired-runtime;; esac\n"} {
		if err := os.WriteFile(filepath.Join(prefix, name), []byte(body), 0755); err != nil {
			t.Fatal(err)
		}
	}
	s, err := (ExecRunner{}).StartStream(CommandPlan{Agent: "pi", Executable: "pi", Args: []string{"--mode", "rpc"}, Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	if line := <-s.Lines(); line != "paired-runtime" {
		t.Fatalf("stream returned %q", line)
	}
	if err := s.Wait(); err != nil {
		t.Fatal(err)
	}
}
