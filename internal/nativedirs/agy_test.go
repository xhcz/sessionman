package nativedirs

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xhcz/sessionman/internal/hookmount"
)

type agyHookHandler struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

type agyHookGroup struct {
	Matcher string           `json:"matcher"`
	Hooks   []agyHookHandler `json:"hooks"`
}

type agyHooksFile struct {
	SessionMan struct {
		SessionStart []agyHookHandler `json:"SessionStart"`
		PreToolUse   []agyHookGroup   `json:"PreToolUse"`
		Stop         []agyHookHandler `json:"Stop"`
	} `json:"sessionman"`
}

func agyTestEnv(t *testing.T) (home, configDir string) {
	t.Helper()
	tmp := t.TempDir()
	home = filepath.Join(tmp, "home")
	configDir = filepath.Join(tmp, "config")
	for _, dir := range []string{home, configDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("SM_AGENTS_DIR", "")
	t.Setenv("SM_CONFIG_DIR", "")
	t.Setenv("SM_SESSION_DIR", "")
	return home, configDir
}

func readAgyHooksJSON(t *testing.T, path string) agyHooksFile {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var parsed agyHooksFile
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("parse %s: %v\n%s", path, err, string(data))
	}
	return parsed
}

func decodeAgyBridgeHandler(t *testing.T, command string) hookmount.Handler {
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
	var handler hookmount.Handler
	if err := json.Unmarshal(raw, &handler); err != nil {
		t.Fatalf("unmarshal handler %q: %v", string(raw), err)
	}
	return handler
}

func assertAgyPluginMounted(t *testing.T, geminiDir string) agyHooksFile {
	t.Helper()

	genData, err := os.ReadFile(filepath.Join(geminiDir, generatedMarker))
	if err != nil {
		t.Fatalf("read %s: %v", generatedMarker, err)
	}
	var generated []string
	if err := json.Unmarshal(genData, &generated); err != nil {
		t.Fatalf("parse %s: %v", generatedMarker, err)
	}
	if !slices.Contains(generated, "config/plugins/sessionman") {
		t.Fatalf("%s = %v, want config/plugins/sessionman", generatedMarker, generated)
	}

	pluginDir := filepath.Join(geminiDir, "config", "plugins", "sessionman")
	var pluginMeta struct {
		Name string `json:"name"`
	}
	pluginBytes, err := os.ReadFile(filepath.Join(pluginDir, "plugin.json"))
	if err != nil {
		t.Fatalf("read plugin.json: %v", err)
	}
	if err := json.Unmarshal(pluginBytes, &pluginMeta); err != nil || pluginMeta.Name != "sessionman" {
		t.Fatalf("plugin.json = %q, err=%v; want name=sessionman", string(pluginBytes), err)
	}

	var mcpMeta struct {
		Servers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	mcpBytes, err := os.ReadFile(filepath.Join(pluginDir, "mcp_config.json"))
	if err != nil {
		t.Fatalf("read mcp_config.json: %v", err)
	}
	if err := json.Unmarshal(mcpBytes, &mcpMeta); err != nil {
		t.Fatalf("parse mcp_config.json: %v", err)
	}
	srv, ok := mcpMeta.Servers["sessionman"]
	if !ok || srv.Command == "" || !slices.Equal(srv.Args, []string{"mcp", "__agy_serve"}) {
		t.Fatalf("mcp_config.json sessionman server = %+v, ok=%v", srv, ok)
	}

	return readAgyHooksJSON(t, filepath.Join(pluginDir, "hooks.json"))
}

func TestResolveAgyConfigDirWithoutHooksMountsRoleHook(t *testing.T) {
	home, configDir := agyTestEnv(t)

	ad, err := Resolve("agy", Dirs{ConfigDir: configDir})
	if err != nil {
		t.Fatalf("Resolve(agy): %v", err)
	}
	if ad.Shadow == "" || strings.Contains(ad.Shadow, "pending") {
		t.Fatalf("Shadow = %q, want finalized shadow path", ad.Shadow)
	}
	geminiDir := filepath.Join(ad.Shadow, ".gemini")
	if !slices.Contains(ad.Args, "--gemini_dir="+geminiDir) {
		t.Fatalf("Args = %v, want --gemini_dir=%s", ad.Args, geminiDir)
	}

	// Verify deterministic sorted order of plugin PatchFiles.
	var patchNames []string
	pluginPrefix := filepath.Join(geminiDir, "config", "plugins", "sessionman") + string(filepath.Separator)
	for _, pf := range ad.PatchFiles {
		if strings.HasPrefix(pf.Path, pluginPrefix) {
			patchNames = append(patchNames, filepath.Base(pf.Path))
		}
	}
	if want := []string{"hooks.json", "mcp_config.json", "plugin.json"}; !slices.Equal(patchNames, want) {
		t.Fatalf("plugin PatchFiles = %v, want %v", patchNames, want)
	}

	if err := Prepare(ad); err != nil {
		t.Fatalf("Prepare(agy): %v", err)
	}

	hooks := assertAgyPluginMounted(t, geminiDir)
	if len(hooks.SessionMan.SessionStart) != 2 {
		t.Fatalf("sessionman.SessionStart = %+v, want 2 handlers (__agy_role + __session_start agy)", hooks.SessionMan.SessionStart)
	}
	roleHandler := hooks.SessionMan.SessionStart[0]
	if roleHandler.Type != "command" || roleHandler.Timeout != 5 || !strings.Contains(roleHandler.Command, "hook __agy_role") {
		t.Fatalf("SessionStart[0] = %+v, want command with hook __agy_role and timeout 5", roleHandler)
	}
	trackHandler := hooks.SessionMan.SessionStart[1]
	if trackHandler.Type != "command" || trackHandler.Timeout != 5 || !strings.Contains(trackHandler.Command, "hook __session_start agy") {
		t.Fatalf("SessionStart[1] = %+v, want command with hook __session_start agy and timeout 5", trackHandler)
	}
	if len(hooks.SessionMan.PreToolUse) != 0 || len(hooks.SessionMan.Stop) != 0 {
		t.Fatalf("unexpected extra hooks: PreToolUse=%+v Stop=%+v", hooks.SessionMan.PreToolUse, hooks.SessionMan.Stop)
	}

	// Native ~/.gemini/config (and plugins) must not be created or polluted.
	if _, err := os.Stat(filepath.Join(home, ".gemini", "config")); !os.IsNotExist(err) {
		t.Fatalf("native ~/.gemini/config exists or stat error: %v", err)
	}

	// Verify shadow completion marker and deterministic shadow hash on repeated Resolve.
	markerData, err := os.ReadFile(filepath.Join(ad.Shadow, shadowCompleteMarker))
	if err != nil {
		t.Fatalf("read %s: %v", shadowCompleteMarker, err)
	}
	if string(markerData) != ad.shadowHash || len(markerData) != 64 {
		t.Fatalf("shadow marker = %q, want hash %q", string(markerData), ad.shadowHash)
	}

	again, err := Resolve("agy", Dirs{ConfigDir: configDir})
	if err != nil {
		t.Fatalf("second Resolve(agy): %v", err)
	}
	if again.Shadow != ad.Shadow || again.shadowHash != ad.shadowHash {
		t.Fatalf("second Resolve gave shadow=%q hash=%q, want shadow=%q hash=%q", again.Shadow, again.shadowHash, ad.Shadow, ad.shadowHash)
	}
	if err := Prepare(again); err != nil {
		t.Fatalf("second Prepare(agy): %v", err)
	}
}

func TestResolveAgyConfigDirWithCustomHooksPreservesHooksAndMountsRoleHook(t *testing.T) {
	home, baseConfig := agyTestEnv(t)
	customConfig := filepath.Join(t.TempDir(), "custom-config")
	if err := os.MkdirAll(customConfig, 0o755); err != nil {
		t.Fatal(err)
	}

	hooksConfig := `{
  "hooks": {
    "SessionStart": [
      {
        "hooks": [
          {"type": "command", "command": "echo custom-start", "timeout": 10}
        ]
      }
    ],
    "PreToolUse": [
      {
        "hooks": [
          {"type": "command", "command": "echo custom-pretool", "timeout": 15}
        ]
      }
    ]
  }
}`
	if err := os.WriteFile(filepath.Join(customConfig, "hooks.json"), []byte(hooksConfig), 0o600); err != nil {
		t.Fatal(err)
	}

	baseAd, err := Resolve("agy", Dirs{ConfigDir: baseConfig})
	if err != nil {
		t.Fatalf("Resolve(agy, base): %v", err)
	}
	customAd, err := Resolve("agy", Dirs{ConfigDir: customConfig})
	if err != nil {
		t.Fatalf("Resolve(agy, custom): %v", err)
	}
	if customAd.Shadow == baseAd.Shadow || customAd.shadowHash == baseAd.shadowHash {
		t.Fatalf("custom hooks reused no-hooks shadow %q (hash %q)", baseAd.Shadow, baseAd.shadowHash)
	}
	if err := Prepare(customAd); err != nil {
		t.Fatalf("Prepare(agy, custom): %v", err)
	}

	geminiDir := filepath.Join(customAd.Shadow, ".gemini")
	hooks := assertAgyPluginMounted(t, geminiDir)

	if len(hooks.SessionMan.SessionStart) != 3 {
		t.Fatalf("sessionman.SessionStart = %+v, want 3 handlers (custom + __agy_role + __session_start agy)", hooks.SessionMan.SessionStart)
	}
	customStart := hooks.SessionMan.SessionStart[0]
	if !strings.Contains(customStart.Command, "hook __dispatch --agent agy --event SessionStart --handler ") {
		t.Fatalf("SessionStart[0].Command = %q, want dispatch command", customStart.Command)
	}
	decodedStart := decodeAgyBridgeHandler(t, customStart.Command)
	if decodedStart.Command != "echo custom-start" || decodedStart.Timeout != 10 {
		t.Fatalf("decoded SessionStart handler = %+v, want command=echo custom-start timeout=10", decodedStart)
	}

	roleStart := hooks.SessionMan.SessionStart[1]
	if roleStart.Type != "command" || roleStart.Timeout != 5 || !strings.Contains(roleStart.Command, "hook __agy_role") {
		t.Fatalf("SessionStart[1] = %+v, want __agy_role hook", roleStart)
	}
	trackStart := hooks.SessionMan.SessionStart[2]
	if trackStart.Type != "command" || trackStart.Timeout != 5 || !strings.Contains(trackStart.Command, "hook __session_start agy") {
		t.Fatalf("SessionStart[2] = %+v, want __session_start agy hook", trackStart)
	}

	if len(hooks.SessionMan.PreToolUse) != 1 {
		t.Fatalf("sessionman.PreToolUse = %+v, want 1 matcher group", hooks.SessionMan.PreToolUse)
	}
	preGroup := hooks.SessionMan.PreToolUse[0]
	if preGroup.Matcher != "*" || len(preGroup.Hooks) != 1 {
		t.Fatalf("PreToolUse[0] = %+v, want matcher=* and 1 hook", preGroup)
	}
	if !strings.Contains(preGroup.Hooks[0].Command, "hook __dispatch --agent agy --event PreToolUse --handler ") {
		t.Fatalf("PreToolUse[0].Hooks[0].Command = %q, want dispatch command", preGroup.Hooks[0].Command)
	}
	decodedPre := decodeAgyBridgeHandler(t, preGroup.Hooks[0].Command)
	if decodedPre.Command != "echo custom-pretool" || decodedPre.Timeout != 15 {
		t.Fatalf("decoded PreToolUse handler = %+v, want command=echo custom-pretool timeout=15", decodedPre)
	}

	if _, err := os.Stat(filepath.Join(home, ".gemini", "config")); !os.IsNotExist(err) {
		t.Fatalf("native ~/.gemini/config exists or stat error: %v", err)
	}
}

func TestResolveAgyConfigDirWithSessionDirStillMountsRoleHook(t *testing.T) {
	home, configDir := agyTestEnv(t)
	sessionDir := filepath.Join(t.TempDir(), "sessions")

	ad, err := Resolve("agy", Dirs{SessionDir: sessionDir, ConfigDir: configDir})
	if err != nil {
		t.Fatalf("Resolve(agy): %v", err)
	}
	if err := Prepare(ad); err != nil {
		t.Fatalf("Prepare(agy): %v", err)
	}

	geminiDir := filepath.Join(ad.Shadow, ".gemini")
	if !slices.Contains(ad.Args, "--gemini_dir="+geminiDir) {
		t.Fatalf("Args = %v, want --gemini_dir=%s", ad.Args, geminiDir)
	}
	wantAppData := filepath.Join(sessionDir, "agy")
	if ad.AppDataDir != wantAppData || !slices.Equal(ad.SessionRoots, []string{wantAppData}) {
		t.Fatalf("AppDataDir=%q SessionRoots=%v, want %q", ad.AppDataDir, ad.SessionRoots, wantAppData)
	}
	var appDataArg string
	for _, arg := range ad.Args {
		if rel, ok := strings.CutPrefix(arg, "--app_data_dir="); ok {
			appDataArg = rel
		}
	}
	if appDataArg == "" {
		t.Fatalf("Args = %v, missing --app_data_dir", ad.Args)
	}
	if got := filepath.Clean(filepath.Join(geminiDir, appDataArg)); got != wantAppData {
		t.Fatalf("resolved --app_data_dir = %q, want %q", got, wantAppData)
	}

	hooks := assertAgyPluginMounted(t, geminiDir)
	if len(hooks.SessionMan.SessionStart) != 2 || !strings.Contains(hooks.SessionMan.SessionStart[0].Command, "hook __agy_role") || !strings.Contains(hooks.SessionMan.SessionStart[1].Command, "hook __session_start agy") {
		t.Fatalf("sessionman.SessionStart = %+v, want __agy_role and __session_start agy hooks", hooks.SessionMan.SessionStart)
	}

	// With both S and C set, native ~/.gemini must not be created at all.
	if _, err := os.Stat(filepath.Join(home, ".gemini")); !os.IsNotExist(err) {
		t.Fatalf("native ~/.gemini exists or stat error: %v", err)
	}
}

func TestResolveAgyNonExistentConfigDirMountsRoleHook(t *testing.T) {
	home, _ := agyTestEnv(t)
	missingConfigDir := filepath.Join(t.TempDir(), "does-not-exist")

	ad, err := Resolve("agy", Dirs{ConfigDir: missingConfigDir})
	if err != nil {
		t.Fatalf("Resolve(agy): %v", err)
	}
	if err := Prepare(ad); err != nil {
		t.Fatalf("Prepare(agy): %v", err)
	}

	geminiDir := filepath.Join(ad.Shadow, ".gemini")
	hooks := assertAgyPluginMounted(t, geminiDir)
	if len(hooks.SessionMan.SessionStart) != 2 || !strings.Contains(hooks.SessionMan.SessionStart[0].Command, "hook __agy_role") || !strings.Contains(hooks.SessionMan.SessionStart[1].Command, "hook __session_start agy") {
		t.Fatalf("sessionman.SessionStart = %+v, want __agy_role and __session_start agy hooks", hooks.SessionMan.SessionStart)
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "config")); !os.IsNotExist(err) {
		t.Fatalf("native ~/.gemini/config exists or stat error: %v", err)
	}
}

func TestResolveAgyWritesMinimumAgent(t *testing.T) {
	_, configDir := agyTestEnv(t)

	ad, err := Resolve("agy", Dirs{ConfigDir: configDir})
	if err != nil {
		t.Fatalf("Resolve(agy): %v", err)
	}
	if err := Prepare(ad); err != nil {
		t.Fatalf("Prepare(agy): %v", err)
	}

	agentPath := filepath.Join(ad.Shadow, ".gemini", "config", "agents", "sessionman-minimum.md")
	data, err := os.ReadFile(agentPath)
	if err != nil {
		t.Fatalf("read minimum agent %s: %v", agentPath, err)
	}
	body := string(data)
	for _, want := range []string{"name: sessionman-minimum", "mainAgent: true", "read_file", "edit_file", "write_file", "run_command", "manage_task", "call_mcp_tool", "invoke_subagent", "define_subagent", "manage_subagents", "send_message"} {
		if !strings.Contains(body, want) {
			t.Fatalf("minimum agent missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "swarm") || strings.Contains(body, "search_web") {
		t.Fatalf("minimum agent should exclude non-core tools:\n%s", body)
	}
}
