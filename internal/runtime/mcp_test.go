package runtime

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/xhcz/sessionman/internal/agentparams"
)

func TestClaudeMCPPrivateFileAndPlanRedaction(t *testing.T) {
	const body = `{"mcpServers":{"route":{"env":{"CUSTOM_VALUE":"visible-in-private-file"}}}}`
	plan := CommandPlan{
		Args:      []string{"-p", "--", "prompt"},
		ClaudeMCP: []byte(body),
		Env: map[string]string{
			agentparams.PiMCPConfigEnv: body,
		},
	}
	done, err := prepareClaudeMCP(&plan)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
	i := slices.Index(plan.Args, "--mcp-config")
	if i < 0 || i+2 >= len(plan.Args) || plan.Args[i+2] != "--" {
		t.Fatalf("bad configuration flag placement: %v", plan.Args)
	}
	path := plan.Args[i+1]
	if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("MCP config file permissions: %v (%v)", info, err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != body {
		t.Fatalf("private file does not contain merged config: %v", err)
	}
	plan.Args = []string{"--mcp-config", body, body, "--strict-mcp-config", "--mcp-config=" + body}
	raw, err := json.Marshal(redactPlan(plan))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "CUSTOM_VALUE") || strings.Contains(string(raw), "visible-in-private-file") {
		t.Fatalf("configuration body leaked to the command log: %s", raw)
	}
	done()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("MCP config file was not removed: %v", err)
	}
}
