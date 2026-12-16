package session

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhcz/sessionman/sdk"
)

func TestSessionOpenTurnAndSteer(t *testing.T) {
	dir := t.TempDir()
	mockBin := filepath.Join(dir, "pi")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then echo 1.0.0; exit; fi
while IFS= read -r line; do
  case "$line" in
    *'"type":"get_state"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      printf '{"id":"%s","type":"response","command":"get_state","success":true,"data":{"sessionId":"pi-sess-1"}}\n' "$id"
      ;;
    *'"type":"prompt"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      printf '{"id":"%s","type":"response","command":"prompt","success":true,"data":{"disposition":"started"}}\n' "$id"
      ;;
    *'"type":"steer"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      printf '{"id":"%s","type":"response","command":"steer","success":true,"data":{"disposition":"queued"}}\n' "$id"
      printf '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"VERDICT: PASS"}],"usage":{"input":100,"output":20,"totalTokens":120}}}\n'
      printf '{"type":"agent_end"}\n'
      printf '{"type":"agent_settled"}\n'
      ;;
  esac
done
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	isolateShimPath(t, dir)

	var gotUsage string
	h, err := Open(sdk.TurnRequest{
		Agent: "pi",
		Cwd:   dir,
		OnUsage: func(u json.RawMessage) {
			gotUsage = string(u)
		},
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer h.Close()

	if _, err := h.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	res, err := h.Turn(context.Background(), "check", func() {
		disp, steerErr := h.Steer(context.Background(), "claimed foo.go")
		if steerErr != nil || disp != sdk.Steered {
			t.Errorf("Steer got disp=%q err=%v", disp, steerErr)
		}
	})
	if err != nil {
		t.Fatalf("Turn failed: %v", err)
	}
	if !res.Completed || res.Text != "VERDICT: PASS" {
		t.Fatalf("unexpected TurnResult: %+v", res)
	}
	if gotUsage == "" {
		t.Fatal("expected OnUsage callback to fire before turn settled")
	}
}

func TestOpenConfigDirSetsChildPiHome(t *testing.T) {
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "bin")
	home := filepath.Join(tmp, "home")
	configDir := filepath.Join(tmp, "config")
	envFile := filepath.Join(tmp, "child.env")
	for _, dir := range []string{bin, filepath.Join(home, ".pi", "agent"), configDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 1.0.0; exit; fi\nprintf '%s\\n%s\\n' \"$PI_CODING_AGENT_DIR\" \"$SM_CONFIG_DIR\" > " + envFile + "\ncat >/dev/null\n"
	if err := os.WriteFile(filepath.Join(bin, "pi"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	isolateShimPath(t, bin)
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("SM_NATIVE_PI_CODING_AGENT_DIR", "")
	t.Setenv("SM_CONFIG_DIR", "")

	h, err := Open(sdk.TurnRequest{Agent: "pi", Cwd: tmp, ConfigDir: configDir})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	h.Close()

	data, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("child env not recorded: %v", err)
	}
	shadow, rest, _ := strings.Cut(string(data), "\n")
	shadowRoot := filepath.Join(home, ".local", "state", "sessionman", "shadow")
	if filepath.Dir(filepath.Dir(shadow)) != shadowRoot || filepath.Base(shadow) != "pi" || rest != configDir+"\n" {
		t.Fatalf("child env = %q, want <%s>/<hash>/pi and %s", data, shadowRoot, configDir)
	}
	if got := os.Getenv("SM_CONFIG_DIR"); got != "" {
		t.Fatalf("sm process env mutated: SM_CONFIG_DIR=%q", got)
	}
	if _, err := os.Lstat(filepath.Join(shadow, "models.json")); err != nil {
		t.Fatalf("shadow models.json missing: %v", err)
	}
}

func TestOpenRejectsRelativeConfigDir(t *testing.T) {
	if _, err := Open(sdk.TurnRequest{Agent: "pi", ConfigDir: "relative/config"}); err == nil {
		t.Fatal("expected error for relative ConfigDir")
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
