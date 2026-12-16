package agentparams

import (
	"fmt"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// CodexFileAuthArgs pins Codex to file credentials (auth.json): sm relocates
// CODEX_HOME for S/C isolation, and keyring entries are keyed by that path.
// The -c override keeps the user's config.toml untouched.
func CodexFileAuthArgs() []string {
	return []string{"-c", `cli_auth_credentials_store="file"`}
}

// codexMinimumDisabledFeatures lists built-in optional features disabled under
// --minimum so Codex stays focused on core coding primitives plus explicitly
// mounted skills and MCP servers.
var codexMinimumDisabledFeatures = []string{
	"apps",
	"browser_use",
	"computer_use",
	"in_app_browser",
	"in_app_voice",
}

func buildCodex(t Transport, r Request) (Plan, error) {
	if t != Interactive && t != AppServer && t != Exec {
		return unsupported("codex", t, "transport")
	}
	if err := requireUUID("Codex resume", r.Session); err != nil {
		return Plan{}, err
	}
	if t != Exec && r.UserConfig != nil && !*r.UserConfig {
		return unsupported("codex", t, "user_config=false")
	}
	mcp, err := codexEffectiveMCP(r)
	if err != nil {
		return Plan{}, err
	}
	if t == AppServer {
		config := map[string]any{}
		if r.Effort != "" {
			config["model_reasoning_effort"] = r.Effort
		}
		if len(mcp.Servers) > 0 {
			config["mcp_servers"] = CodexMCPConfig(mcp)
		}
		if r.Minimum {
			config["web_search"] = "disabled"
			features := make(map[string]any, len(codexMinimumDisabledFeatures))
			for _, feature := range codexMinimumDisabledFeatures {
				features[feature] = false
			}
			config["features"] = features
		}
		params := map[string]any{}
		if r.Cwd != "" {
			params["cwd"] = r.Cwd
		}
		if r.Model != "" {
			params["model"] = r.Model
		}
		if r.SystemPrompt != "" {
			params["developerInstructions"] = r.SystemPrompt
		}
		if len(config) > 0 {
			params["config"] = config
		}
		if r.Mode == ModeYolo {
			params["approvalPolicy"] = "never"
			params["sandbox"] = "danger-full-access"
		}
		return Plan{Executable: "codex", Args: append(append(CodexFileAuthArgs(), "app-server"), r.Flags...), Params: params, Session: r.Session}, nil
	}
	args := CodexFileAuthArgs()
	if t == Exec {
		args = append(args, "exec")
		if r.Session != "" {
			args = append(args, "resume", r.Session)
		}
		args = append(args, "--json")
		if r.UserConfig != nil && !*r.UserConfig {
			args = append(args, "--ignore-user-config")
		}
	} else if r.Session != "" {
		args = append(args, "resume", r.Session)
	}
	if r.Mode == ModeYolo {
		args = append(args, "--dangerously-bypass-approvals-and-sandbox")
	}
	if r.Effort != "" {
		args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", r.Effort))
	}
	if r.SystemPrompt != "" {
		args = append(args, "-c", fmt.Sprintf("developer_instructions=%q", r.SystemPrompt))
	}
	if r.Minimum {
		args = append(args, "-c", `web_search="disabled"`)
		for _, feature := range codexMinimumDisabledFeatures {
			args = append(args, "-c", fmt.Sprintf("features.%s=false", feature))
		}
	}
	args = append(args, codexMCPArgs(mcp)...)
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	args = append(args, r.Flags...)
	return Plan{Args: args}, nil
}

// Config discovery must use the same native configuration selection as execution.
func CodexConfigArgs(r Request) ([]string, error) {
	if r.UserConfig != nil && !*r.UserConfig {
		return nil, fmt.Errorf("Codex app-server config discovery cannot honor user_config=false")
	}
	var args []string
	for i := 0; i < len(r.Flags); i++ {
		flag := r.Flags[i]
		if flag == "--" {
			break
		}
		switch {
		case flag == "-p" || flag == "--profile" || strings.HasPrefix(flag, "--profile=") || strings.HasPrefix(flag, "-p="):
			return nil, fmt.Errorf("Codex app-server config discovery cannot honor --profile")
		case flag == "--ignore-user-config":
			return nil, fmt.Errorf("Codex app-server config discovery cannot honor --ignore-user-config")
		case flag == "-c" || flag == "--config":
			if i+1 >= len(r.Flags) {
				return nil, fmt.Errorf("%s requires a value", flag)
			}
			args = append(args, flag, r.Flags[i+1])
			i++
		case strings.HasPrefix(flag, "--config="):
			args = append(args, flag)
		}
	}
	return args, nil
}

// codexEffectiveMCP omits a built-in entry before native overrides are applied.
// Explicit entries retain the conflict boundary because a partial merge would
// silently mix credentials or arguments from different server definitions.
func codexEffectiveMCP(r Request) (MCPConfig, error) {
	if len(r.MCP.Servers) == 0 {
		return r.MCP, nil
	}
	mcp := MergeMCP(r.MCP)
	for i := 0; i < len(r.Flags); i++ {
		arg := r.Flags[i]
		if arg == "--" {
			break
		}
		flag, value, inline := strings.Cut(arg, "=")
		switch {
		case flag == "-c" || flag == "--config":
			if !inline {
				if i+1 == len(r.Flags) || r.Flags[i+1] == "--" {
					return MCPConfig{}, fmt.Errorf("%s requires a value", flag)
				}
				i++
				value = r.Flags[i]
			}
		case strings.HasPrefix(arg, "-c") && !strings.HasPrefix(arg, "--"):
			value = strings.TrimPrefix(arg, "-c")
		default:
			continue
		}
		key, _, ok := strings.Cut(value, "=")
		if !ok {
			continue
		}
		var config map[string]any
		if toml.Unmarshal([]byte(key+"=true"), &config) != nil {
			continue
		}
		servers, ok := config["mcp_servers"]
		if !ok {
			continue
		}
		names, scoped := servers.(map[string]any)
		if !scoped {
			// A whole table override names its entries in the value.
			// Parse that table when present so unrelated entries stay mounted.
			config = nil
			if toml.Unmarshal([]byte(value), &config) == nil {
				names, scoped = config["mcp_servers"].(map[string]any)
			}
		}
		for _, name := range serverNames(mcp) {
			if _, overlaps := names[name]; scoped && !overlaps {
				continue
			}
			if !mcp.Servers[name].Builtin {
				return MCPConfig{}, fmt.Errorf("Codex native MCP override conflicts with explicit --mcp-config server %q", name)
			}
			delete(mcp.Servers, name)
		}
	}
	return mcp, nil
}
