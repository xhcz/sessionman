package agentparams

import (
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
)

//go:embed pi_mcp_bridge.ts
var piMCPBridge []byte

const PiMCPConfigEnv = "SM_PI_MCP_CONFIG"

func piMCPBridgePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "sessionman", "extensions", "sessionman-mcp.ts"), nil
}

func PreparePiMCPBridge() error {
	path, err := piMCPBridgePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".pi-mcp-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(piMCPBridge)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}

func buildPi(t Transport, r Request) (Plan, error) {
	if t != Interactive && t != RPC && t != Exec {
		return unsupported("pi", t, "transport")
	}
	if t == Exec {
		if err := requireUUID("Pi exec resume", r.Session); err != nil {
			return Plan{}, err
		}
	}
	args := []string{}
	if t == RPC {
		args = append(args, "--mode", "rpc", "--no-approve")
	}
	if t == Exec {
		args = append(args, "--print", "--mode", "json")
	}
	if r.Session != "" {
		args = append(args, "--session", r.Session)
	}
	if r.Effort != "" {
		args = append(args, "--thinking", r.Effort)
	}
	if r.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", r.SystemPrompt)
	}
	if r.UserConfig != nil && !*r.UserConfig {
		args = append(args, "--no-skills", "--no-prompt-templates")
	}
	if r.Minimum {
		args = append(args, "--tools", "read,bash,edit,write", "--no-themes")
		if r.UserConfig == nil || *r.UserConfig {
			args = append(args, "--no-prompt-templates")
		}
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	plan := Plan{Model: r.Model}
	if r.PiTrackSession || len(r.MCP.Servers) > 0 {
		path, err := piMCPBridgePath()
		if err != nil {
			return Plan{}, err
		}
		config := struct {
			MCPConfig
			Builtin bool `json:"builtin,omitempty"`
		}{r.MCP, r.MCP.Servers["sessionman"].Builtin}
		raw, err := json.Marshal(config)
		if err != nil {
			return Plan{}, err
		}
		plan.Env = map[string]string{PiMCPConfigEnv: string(raw)}
		args = append(args, "--extension", path)
	}
	plan.Args = append(args, r.Flags...)
	if t == RPC {
		plan.Executable = "pi"
	}
	return plan, nil
}
