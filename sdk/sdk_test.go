package sdk

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRunTurnValidation(t *testing.T) {
	if _, err := RunTurn(context.Background(), TurnRequest{}); err == nil {
		t.Fatal("expected error for empty agent")
	}
	if _, err := RunTurn(context.Background(), TurnRequest{Agent: "unknown"}); err == nil {
		t.Fatal("expected error for unsupported agent")
	}
}

func TestRunTurnAGYACP(t *testing.T) {
	dir := t.TempDir()
	mockBin := filepath.Join(dir, "agy")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then echo 1.0.0; exit; fi
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1}}\n' "$id"
      ;;
    *'"method":"session/new"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"sess-sdk"}}\n' "$id"
      ;;
    *'"method":"session/set_model"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id"
      ;;
    *'"method":"session/prompt"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-sdk","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"VERDICT: PASS"}}}}\n'
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id"
      ;;
  esac
done
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	isolateShimPath(t, dir)

	res, err := RunTurn(context.Background(), TurnRequest{
		Agent:  "agy",
		Cwd:    dir,
		Model:  "gemini-flash",
		Mode:   ModeYolo,
		Prompt: "check",
	})
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if !res.Completed || res.Text != "VERDICT: PASS" {
		t.Fatalf("got %+v, want Completed=true Text='VERDICT: PASS'", res)
	}
}

// A broken fixture must never fall through to an installed, signed-in agent.
func isolateShimPath(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SM_CLI_INSTALL_ROOT", "")
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	for _, name := range []string{"sed", "cat"} {
		tool, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(tool, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}
