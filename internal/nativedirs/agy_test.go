package nativedirs

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xhcz/sessionman/internal/agentparams"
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

	ad, err := ResolveAgyLaunch(Dirs{ConfigDir: configDir}, agentparams.Request{Minimum: true}, agentparams.ACP)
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
	for _, want := range []string{"name: sessionman-minimum", "mainAgent: true", "read_file", "edit_file", "write_file", "run_command", "manage_task", "invoke_subagent", "define_subagent", "manage_subagents", "send_message"} {
		if !strings.Contains(body, want) {
			t.Fatalf("minimum agent missing %q:\n%s", want, body)
		}
	}
	for _, forbidden := range []string{"call_mcp_tool", "list_resources", "read_resource", "swarm", "search_web"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("minimum agent should exclude %q:\n%s", forbidden, body)
		}
	}
}

func TestAgyLaunchEffectiveMCPAndParallelShadows(t *testing.T) {
	home, _ := agyTestEnv(t)
	configPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveAgyLaunch(Dirs{}, agentparams.Request{}, agentparams.Exec); err != nil {
		t.Fatalf("empty native MCP file prevented launch: %v", err)
	}
	native := []byte(`{"mcpServers":{"native":{"command":"native-command"},"same":{"command":"old","args":["old"],"env":{"OLD":"value"}},"ignored":{"disabled":true,"command":"ignore"},"network":{"httpUrl":"https://example.invalid/mcp","headers":{"Example":"value"}}}}`)
	if err := os.WriteFile(configPath, native, 0600); err != nil {
		t.Fatal(err)
	}
	req := agentparams.Request{
		Minimum: true,
		MCP: agentparams.MCPConfig{Servers: map[string]agentparams.MCPServer{
			"same": {Command: "replacement"},
		}},
	}
	t.Setenv("SM_DISABLE_BUILTIN_MCP", "")
	on, err := ResolveAgyLaunch(Dirs{}, req, agentparams.Exec)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SM_DISABLE_BUILTIN_MCP", "1")
	interactive := req
	interactive.SystemPrompt = "role instructions"
	off, err := ResolveAgyLaunch(Dirs{}, interactive, agentparams.Interactive)
	if err != nil {
		t.Fatal(err)
	}
	acp, err := ResolveAgyLaunch(Dirs{}, req, agentparams.ACP)
	if err != nil {
		t.Fatal(err)
	}
	if on.Shadow == off.Shadow || on.MCP.Servers["sessionman"].Command == "" || off.MCP.Servers["sessionman"].Command != "" {
		t.Fatalf("automatic registration shared a shadow: on=%s off=%s", on.Shadow, off.Shadow)
	}
	req.MCP = acp.MCP
	plan, err := agentparams.Build("agy", agentparams.ACP, req)
	if err != nil {
		t.Fatal(err)
	}
	params, err := json.Marshal(plan.Params["mcpServers"])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"native-command", "replacement", "example.invalid", "Example"} {
		if !strings.Contains(string(params), want) {
			t.Fatalf("ACP minimum missed %q: %s", want, params)
		}
	}
	for _, unwanted := range []string{`"OLD"`, `"old"`, `"ignored"`, `"sessionman"`} {
		if strings.Contains(string(params), unwanted) {
			t.Fatalf("ACP minimum included obsolete server data %q: %s", unwanted, params)
		}
	}

	done := make(chan error, 3)
	for _, ad := range []*AgentDirs{on, off, acp} {
		go func() { done <- Prepare(ad) }()
	}
	for range 3 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for _, ad := range []*AgentDirs{on, off} {
		config := read(filepath.Join(ad.ConfigDir, "mcp_config.json"))
		if !strings.Contains(config, "replacement") || !strings.Contains(config, "native-command") || strings.Contains(config, `"OLD"`) {
			t.Fatalf("AGY file mount has wrong entries: %s", config)
		}
		mcpPlugin := read(filepath.Join(ad.ConfigDir, "plugins", "sessionman", "mcp_config.json"))
		if strings.Contains(mcpPlugin, "__agy_serve") != (ad == on) {
			t.Fatalf("wrong automatic registration in %s: %s", ad.Shadow, mcpPlugin)
		}
		hooks := read(filepath.Join(ad.ConfigDir, "plugins", "sessionman", "hooks.json"))
		if !strings.Contains(hooks, "__session_start agy") || (ad == off && !strings.Contains(hooks, "__agy_role")) {
			t.Fatal("AGY tracking or role hook missing")
		}
		if !strings.Contains(read(filepath.Join(ad.ConfigDir, "agents", "sessionman-minimum-mcp.md")), "call_mcp_tool") {
			t.Fatal("AGY minimum profile lost MCP tools")
		}
	}
	if got := read(configPath); got != string(native) {
		t.Fatalf("native MCP config changed: %s", got)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(configPath), "agents")); !os.IsNotExist(err) {
		t.Fatalf("native minimum profile was written: %v", err)
	}
}

func TestAgyManagedMCPPrecedesAutomaticRegistration(t *testing.T) {
	_, config := agyTestEnv(t)
	if err := os.WriteFile(filepath.Join(config, "mcp_config.json"), []byte(`{"mcpServers":{"sessionman":{"command":"managed"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	request := agentparams.Request{MCP: agentparams.MCPConfig{Servers: map[string]agentparams.MCPServer{
		"sessionman": {Command: "automatic", Builtin: true},
	}}}
	ad, err := ResolveAgyLaunch(Dirs{ConfigDir: config}, request, agentparams.ACP)
	if err != nil {
		t.Fatal(err)
	}
	if got := ad.MCP.Servers["sessionman"]; got.Command != "managed" || got.Builtin {
		t.Fatalf("automatic MCP replaced the managed entry: %+v", got)
	}
}
