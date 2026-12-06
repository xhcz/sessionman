package hookmount

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func decodeHandlerFromCommand(t *testing.T, command string) Handler {
	t.Helper()
	const flag = "--handler "
	idx := strings.Index(command, flag)
	if idx < 0 {
		t.Fatalf("command %q missing %q", command, flag)
	}
	payload := strings.Fields(command[idx+len(flag):])[0]
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		t.Fatalf("decode handler payload %q: %v", payload, err)
	}
	var handler Handler
	if err := json.Unmarshal(raw, &handler); err != nil {
		t.Fatalf("unmarshal handler %q: %v", string(raw), err)
	}
	return handler
}

func TestAgyPluginWithRole(t *testing.T) {
	const executable = "/usr/local/bin/sm"

	t.Run("nil hooks without role hook emits SessionStart __session_start agy", func(t *testing.T) {
		files, err := AgyPluginWithRole(executable, nil, false)
		if err != nil {
			t.Fatalf("AgyPluginWithRole: %v", err)
		}
		if _, ok := files["plugin.json"]; !ok {
			t.Fatalf("missing plugin.json")
		}
		mcpRaw, ok := files["mcp_config.json"]
		if !ok {
			t.Fatalf("missing mcp_config.json")
		}
		hooksRaw, ok := files["hooks.json"]
		if !ok {
			t.Fatalf("missing hooks.json when hooks=nil and includeRole=false")
		}

		var mcp struct {
			Servers map[string]struct {
				Command string   `json:"command"`
				Args    []string `json:"args"`
			} `json:"mcpServers"`
		}
		if err := json.Unmarshal(mcpRaw, &mcp); err != nil {
			t.Fatalf("parse mcp_config.json: %v", err)
		}
		srv := mcp.Servers["sessionman"]
		if srv.Command != executable || !slices.Equal(srv.Args, []string{"mcp", "__agy_serve"}) {
			t.Fatalf("mcp sessionman = %+v, want command=%q args=[mcp __agy_serve]", srv, executable)
		}

		var parsed struct {
			SessionMan map[string]json.RawMessage `json:"sessionman"`
		}
		if err := json.Unmarshal(hooksRaw, &parsed); err != nil {
			t.Fatalf("parse hooks.json: %v", err)
		}
		if len(parsed.SessionMan) != 1 {
			t.Fatalf("sessionman events = %v, want only SessionStart", parsed.SessionMan)
		}
		var start []nativeHandler
		if err := json.Unmarshal(parsed.SessionMan["SessionStart"], &start); err != nil {
			t.Fatalf("parse SessionStart: %v", err)
		}
		wantTrackCmd := shellExecutable(executable) + " hook __session_start agy"
		if len(start) != 1 || start[0].Type != "command" || start[0].Command != wantTrackCmd || start[0].Timeout != 5 {
			t.Fatalf("SessionStart = %+v, want single tracking handler %q", start, wantTrackCmd)
		}

		// AgyPlugin wrapper must behave identically to AgyPluginWithRole(..., false).
		wrapped, err := AgyPlugin(executable, nil)
		if err != nil {
			t.Fatalf("AgyPlugin: %v", err)
		}
		if string(wrapped["hooks.json"]) != string(hooksRaw) {
			t.Fatalf("AgyPlugin(nil) hooks.json = %q, want %q", string(wrapped["hooks.json"]), string(hooksRaw))
		}
	})

	t.Run("nil hooks with role hook emits SessionStart __agy_role and __session_start agy", func(t *testing.T) {
		files, err := AgyPluginWithRole(executable, nil, true)
		if err != nil {
			t.Fatalf("AgyPluginWithRole: %v", err)
		}
		hooksRaw, ok := files["hooks.json"]
		if !ok {
			t.Fatalf("missing hooks.json when includeRole=true")
		}
		var parsed struct {
			SessionMan map[string]json.RawMessage `json:"sessionman"`
		}
		if err := json.Unmarshal(hooksRaw, &parsed); err != nil {
			t.Fatalf("parse hooks.json: %v", err)
		}
		if len(parsed.SessionMan) != 1 {
			t.Fatalf("sessionman events = %v, want only SessionStart", parsed.SessionMan)
		}
		var start []nativeHandler
		if err := json.Unmarshal(parsed.SessionMan["SessionStart"], &start); err != nil {
			t.Fatalf("parse SessionStart: %v", err)
		}
		if len(start) != 2 {
			t.Fatalf("SessionStart = %+v, want 2 handlers", start)
		}
		wantCmd := shellExecutable(executable) + " hook __agy_role"
		if start[0].Type != "command" || start[0].Command != wantCmd || start[0].Timeout != 5 {
			t.Fatalf("SessionStart[0] = %+v, want type=command command=%q timeout=5", start[0], wantCmd)
		}
		wantTrackCmd := shellExecutable(executable) + " hook __session_start agy"
		if start[1].Type != "command" || start[1].Command != wantTrackCmd || start[1].Timeout != 5 {
			t.Fatalf("SessionStart[1] = %+v, want type=command command=%q timeout=5", start[1], wantTrackCmd)
		}
	})

	t.Run("custom SessionStart and PreToolUse with role hook preserves both", func(t *testing.T) {
		configDir := t.TempDir()
		rawConfig := `{
  "hooks": {
    "SessionStart": [
      {
        "hooks": [
          {"type": "command", "command": "echo on-start", "timeout": 12}
        ]
      }
    ],
    "PreToolUse": [
      {
        "hooks": [
          {"type": "command", "command": "echo on-tool", "timeout": 20}
        ]
      }
    ],
    "SessionEnd": [
      {
        "hooks": [
          {"type": "command", "command": "echo on-end", "timeout": 2}
        ]
      }
    ]
  }
}`
		if err := os.WriteFile(filepath.Join(configDir, "hooks.json"), []byte(rawConfig), 0o600); err != nil {
			t.Fatal(err)
		}
		loaded, err := Load(configDir)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}

		files, err := AgyPluginWithRole(executable, loaded.Hooks, true)
		if err != nil {
			t.Fatalf("AgyPluginWithRole: %v", err)
		}
		hooksRaw, ok := files["hooks.json"]
		if !ok {
			t.Fatalf("missing hooks.json")
		}
		var parsed struct {
			SessionMan struct {
				SessionStart []nativeHandler `json:"SessionStart"`
				PreToolUse   []nativeGroup   `json:"PreToolUse"`
				SessionEnd   []nativeHandler `json:"SessionEnd"`
			} `json:"sessionman"`
		}
		if err := json.Unmarshal(hooksRaw, &parsed); err != nil {
			t.Fatalf("parse hooks.json: %v", err)
		}
		if len(parsed.SessionMan.SessionEnd) != 0 {
			t.Fatalf("SessionEnd is unsupported on agy and should not be projected: %+v", parsed.SessionMan.SessionEnd)
		}

		if len(parsed.SessionMan.SessionStart) != 3 {
			t.Fatalf("SessionStart = %+v, want 3 handlers", parsed.SessionMan.SessionStart)
		}
		customStart := parsed.SessionMan.SessionStart[0]
		if !strings.Contains(customStart.Command, "hook __dispatch --agent agy --event SessionStart --handler ") {
			t.Fatalf("SessionStart[0].Command = %q, want dispatch command", customStart.Command)
		}
		if got := decodeHandlerFromCommand(t, customStart.Command); got.Command != "echo on-start" || got.Timeout != 12 {
			t.Fatalf("SessionStart[0] decoded = %+v, want command=echo on-start timeout=12", got)
		}
		wantRoleCmd := shellExecutable(executable) + " hook __agy_role"
		roleStart := parsed.SessionMan.SessionStart[1]
		if roleStart.Type != "command" || roleStart.Command != wantRoleCmd || roleStart.Timeout != 5 {
			t.Fatalf("SessionStart[1] = %+v, want role hook %q", roleStart, wantRoleCmd)
		}
		wantTrackCmd := shellExecutable(executable) + " hook __session_start agy"
		trackStart := parsed.SessionMan.SessionStart[2]
		if trackStart.Type != "command" || trackStart.Command != wantTrackCmd || trackStart.Timeout != 5 {
			t.Fatalf("SessionStart[2] = %+v, want tracking hook %q", trackStart, wantTrackCmd)
		}

		if len(parsed.SessionMan.PreToolUse) != 1 {
			t.Fatalf("PreToolUse = %+v, want 1 matcher group", parsed.SessionMan.PreToolUse)
		}
		group := parsed.SessionMan.PreToolUse[0]
		if group.Matcher != "*" || len(group.Hooks) != 1 {
			t.Fatalf("PreToolUse[0] = %+v, want matcher=* and 1 hook", group)
		}
		if !strings.Contains(group.Hooks[0].Command, "hook __dispatch --agent agy --event PreToolUse --handler ") {
			t.Fatalf("PreToolUse[0].Hooks[0].Command = %q, want dispatch command", group.Hooks[0].Command)
		}
		if got := decodeHandlerFromCommand(t, group.Hooks[0].Command); got.Command != "echo on-tool" || got.Timeout != 20 {
			t.Fatalf("PreToolUse[0] decoded = %+v, want command=echo on-tool timeout=20", got)
		}
	})
}
