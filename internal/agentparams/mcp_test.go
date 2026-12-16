package agentparams

import (
	"reflect"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestCodexMCPOverridesAcrossTransports(t *testing.T) {
	config := MCPConfig{Servers: map[string]MCPServer{
		"sessionman": {Command: "sm", Args: []string{"mcp", "serve"}, Env: map[string]string{"OLD_VALUE": "stale"}, Builtin: true},
		"unrelated":  {Command: "other"},
	}}
	for _, transport := range []Transport{Interactive, Exec, AppServer} {
		t.Run(string(transport), func(t *testing.T) {
			for _, flags := range [][]string{
				{"-c", `mcp_servers.sessionman.command="route"`},
				{`--config=mcp_servers."sessionman".command="route"`},
				{`-cmcp_servers.sessionman={command="route"}`},
				{`--config=mcp_servers={sessionman={command="route"}}`},
			} {
				req := Request{MCP: config, Flags: flags}
				plan, err := Build("codex", transport, req)
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Join(plan.Args, " "); strings.Contains(got, "stale") || strings.Contains(got, `command = "sm"`) {
					t.Fatalf("obsolete generated server survived: %s", got)
				}
				if transport == AppServer {
					entries := plan.Params["config"].(map[string]any)["mcp_servers"].(map[string]any)
					if _, exists := entries["sessionman"]; exists {
						t.Fatalf("native override retained automated entry: %v", entries)
					}
				}
				req.MCP = MCPConfig{Servers: map[string]MCPServer{"sessionman": {Command: "explicit"}}}
				if _, err := Build("codex", transport, req); err == nil || !strings.Contains(err.Error(), "--mcp-config") {
					t.Fatalf("native flag %v did not preserve explicit conflict: %v", flags, err)
				}
			}
		})
	}
	args := codexMCPArgs(config)
	got := map[string]any{}
	if err := toml.Unmarshal([]byte(args[1]), &got); err != nil {
		t.Fatal(err)
	}
	entry := got["mcp_servers"].(map[string]any)["sessionman"].(map[string]any)
	if !reflect.DeepEqual(entry["env"], map[string]any{"OLD_VALUE": "stale"}) || len(args) != 4 {
		t.Fatalf("expected one complete assignment per server, got %v", args)
	}
	if !config.Servers["sessionman"].Builtin {
		t.Fatal("constructor mutated the source MCP config")
	}
}
