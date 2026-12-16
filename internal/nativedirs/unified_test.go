package nativedirs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/xhcz/sessionman/internal/agentparams"
)

func TestClaudeUnifiedMCPExplicitEnvWins(t *testing.T) {
	config := agentparams.MCPConfig{Servers: map[string]agentparams.MCPServer{
		"plain":    {Command: "plain"},
		"existing": {Command: "existing", Env: map[string]string{"EXPLICIT": "original"}},
		"shared":   {Command: "shared", Env: map[string]string{"EXPLICIT": "original"}, EnvPassthrough: []string{"EXPLICIT", "LEASE"}},
	}}
	raw, err := agentparams.ClaudeMCPJSON(config)
	if err != nil {
		t.Fatal(err)
	}
	var rendered agentparams.MCPConfig
	if err := json.Unmarshal([]byte(raw), &rendered); err != nil {
		t.Fatal(err)
	}
	if rendered.Servers["plain"].Env != nil || !reflect.DeepEqual(rendered.Servers["existing"].Env, config.Servers["existing"].Env) ||
		!reflect.DeepEqual(rendered.Servers["shared"].Env, map[string]string{"EXPLICIT": "original", "LEASE": "${LEASE:-}"}) {
		t.Fatalf("unexpected shared Claude config: %s", raw)
	}
}

func TestClaudeCombinedMCPConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "managed.json"), []byte(`{"mcpServers":{"managed":{"type":"http","url":"http://localhost:1234"},"sessionman":{"command":"old","args":["mcp","serve"]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := agentparams.Build("claude", agentparams.Stream, agentparams.Request{Cwd: dir,
		MCP: agentparams.MCPConfig{Servers: map[string]agentparams.MCPServer{
			"sessionman": {Command: "sm", Args: []string{"mcp", "serve"}, Builtin: true},
		}},
		Flags: []string{"--mcp-config", "managed.json",
			`--mcp-config={"mcpServers":{"sessionman":{"command":"route"},"explicit":{"command":"echo"}}}`, "--strict-mcp-config"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(plan.Args, "--mcp-config") || slices.Contains(plan.Args, "--allowedTools") ||
		!slices.Contains(plan.Args, "--strict-mcp-config") {
		t.Fatalf("unexpected merged Claude flags: %v", plan.Args)
	}
	config := struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}{}
	if err := json.Unmarshal(plan.ClaudeMCP, &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Servers) != 3 || config.Servers["managed"]["type"] != "http" ||
		config.Servers["sessionman"]["command"] != "route" || config.Servers["sessionman"]["args"] != nil {
		t.Fatalf("incorrect merged config: %s", plan.ClaudeMCP)
	}
}

func TestManagedMCPReplacesSessionMan(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SM_DISABLE_BUILTIN_MCP", "1")
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	for name, data := range map[string]string{
		filepath.Join(dir, "mcp_config.json"):      `{"mcpServers":{"sessionman":{"command":"route","envPassthrough":["TOKEN"]}}}`,
		filepath.Join(dir, "codex", "config.toml"): "[mcp_servers.sessionman]\ncommand = 'old'\nargs = ['mcp', 'serve']\n",
		filepath.Join(home, ".codex", "auth.json"): "{}",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, agent := range []string{"codex", "agy", "pi"} {
		ad, err := Resolve(agent, Dirs{ConfigDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		if !HasSessionManMCP(agent, ad) {
			t.Fatalf("%s did not see the external sessionman server", agent)
		}
		switch agent {
		case "codex":
			for _, file := range ad.PatchFiles {
				if filepath.Base(file.Path) == "config.toml" {
					config := string(file.Content)
					if !strings.Contains(config, "command = 'route'") || strings.Contains(config, "'serve'") {
						t.Fatalf("managed Codex config: %s", config)
					}
				}
			}
		case "agy":
			if len(ad.MCP.Servers) == 0 {
				t.Fatal("AGY non-ACP plan missed the managed MCP server")
			}
			for _, file := range ad.PatchFiles {
				path := filepath.ToSlash(file.Path)
				switch {
				case strings.HasSuffix(path, "/sessionman/mcp_config.json"):
					if strings.Contains(string(file.Content), "__agy_serve") {
						t.Fatalf("AGY remounted built-in MCP: %s", file.Content)
					}
				case strings.HasSuffix(path, "/sessionman-minimum-mcp.md"):
					for _, name := range agentparams.AgyMinimumMCPTools {
						if !strings.Contains(string(file.Content), name) {
							t.Fatalf("AGY MCP profile lacks %s: %s", name, file.Content)
						}
					}
				}
			}
		case "pi":
			req := agentparams.Request{MCP: MountedMCP(agent, agentparams.MCPConfig{}, ad)}
			plan, err := agentparams.Build(agent, agentparams.RPC, req)
			if err != nil || !strings.Contains(plan.Env[agentparams.PiMCPConfigEnv], `"command":"route"`) || !slices.Contains(plan.Args, "--extension") {
				t.Fatalf("Pi managed MCP plan = %+v: %v", plan, err)
			}
		}
	}
}
