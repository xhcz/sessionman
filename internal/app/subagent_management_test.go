package app

import (
	"os"
	"testing"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/runtime"
	"github.com/xhcz/sessionman/internal/subagents"
)

func TestMainAgentMCPPassesExternalEvents(t *testing.T) {
	for _, tc := range []struct {
		name, value     string
		nested, wantEnv bool
	}{
		{name: "unset"},
		{name: "enabled", value: " on ", wantEnv: true},
		{name: "disabled", value: "0", wantEnv: true},
		{name: "nested", value: "1", nested: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SM_HOST_AGENT_DIR", "")
			if tc.nested {
				t.Setenv("SM_HOST_AGENT_DIR", t.TempDir())
			}
			t.Setenv(subagents.ExternalEventsEnv, tc.value)
			if tc.name == "unset" {
				if err := os.Unsetenv(subagents.ExternalEventsEnv); err != nil {
					t.Fatal(err)
				}
			}

			var claude, codex runtime.RunRequest
			if err := injectBuiltinMCP("claude", &claude); err != nil {
				t.Fatal(err)
			}
			if err := injectBuiltinMCP("codex", &codex); err != nil {
				t.Fatal(err)
			}
			for agent, request := range map[string]runtime.RunRequest{"claude": claude, "codex": codex} {
				server, ok := request.MCP.Servers["sessionman"]
				if !ok {
					t.Fatalf("%s SessionMan MCP server missing", agent)
				}
				got, present := server.Env[subagents.ExternalEventsEnv]
				if present != tc.wantEnv || (present && got != tc.value) {
					t.Errorf("%s MCP env %s = %q (present=%t), want %q (present=%t)", agent, subagents.ExternalEventsEnv, got, present, tc.value, tc.wantEnv)
				}
			}
		})
	}
}

func TestExternalMCPReplacesBuiltin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, agent := range []string{"claude", "codex", "pi"} {
		t.Setenv("SM_DISABLE_BUILTIN_MCP", "")
		request := runtime.RunRequest{MCP: agentparams.MCPConfig{Servers: map[string]agentparams.MCPServer{
			"sessionman": {Command: "route"},
		}}}
		if err := injectBuiltinMCP(agent, &request); err != nil {
			t.Fatal(err)
		}
		if server := request.MCP.Servers["sessionman"]; server.Command != "route" || server.Builtin {
			t.Fatalf("%s replaced the external route: %+v", agent, server)
		}
		t.Setenv("SM_DISABLE_BUILTIN_MCP", "1")
		request = runtime.RunRequest{}
		if err := injectBuiltinMCP(agent, &request); err != nil {
			t.Fatal(err)
		}
		if len(request.MCP.Servers) != 0 || (agent == "pi" && !request.PiTrackSession) {
			t.Fatalf("%s with builtin disabled: %+v", agent, request)
		}
	}
}
