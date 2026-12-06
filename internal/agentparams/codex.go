package agentparams

import (
	"fmt"
	"strings"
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
	if t == AppServer {
		config := map[string]any{}
		if r.Effort != "" {
			config["model_reasoning_effort"] = r.Effort
		}
		if len(r.MCP.Servers) > 0 {
			config["mcp_servers"] = CodexMCPConfig(r.MCP)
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
	mcp, err := codexMCPArgs(r.MCP)
	if err != nil {
		return Plan{}, err
	}
	args = append(args, mcp...)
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
