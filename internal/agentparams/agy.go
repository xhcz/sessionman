package agentparams

// AgyMinimumAgentName is the shadow-home custom agent written by nativedirs
// for --minimum runs: core file, shell, background task, and MCP tools only.
const AgyMinimumAgentName = "sessionman-minimum"

func buildAgy(t Transport, r Request) (Plan, error) {
	if t != Interactive && t != ACP && t != Exec {
		return unsupported("agy", t, "transport")
	}
	if t != ACP {
		if err := requireUUID("agy conversation", r.Session); err != nil {
			return Plan{}, err
		}
	}
	if t == ACP {
		args := []string{"acp", "--stdio"}
		if r.Mode == ModeYolo {
			args = append(args, "--dangerously-skip-permissions")
		}
		if (r.UserConfig != nil && !*r.UserConfig) || r.Minimum {
			args = append(args, "--include-default-customizations=false")
		}
		if r.Minimum {
			args = append(args, "--agent", AgyMinimumAgentName)
		}
		args = append(args, r.Flags...)
		return Plan{
			Executable:   "agy",
			Args:         args,
			Params:       map[string]any{"cwd": r.Cwd, "mcpServers": AgyMCPServers(r.MCP)},
			Session:      r.Session,
			Model:        r.Model,
			Effort:       r.Effort,
			SystemPrompt: r.SystemPrompt,
		}, nil
	}
	if len(r.MCP.Servers) > 0 {
		return unsupported("agy", t, "temporary MCP mount")
	}
	if t == Exec && r.SystemPrompt != "" {
		return unsupported("agy", t, "system prompt")
	}
	if r.UserConfig != nil && !*r.UserConfig {
		return unsupported("agy", t, "user_config")
	}
	args := []string{}
	if t == Exec {
		args = append(args, "--input-format", "stream-json", "--output-format", "stream-json")
	}
	if r.Session != "" {
		args = append(args, "--conversation", r.Session)
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	if r.Effort != "" {
		args = append(args, "--effort", r.Effort)
	}
	if r.Mode == ModeYolo {
		args = append(args, "--dangerously-skip-permissions")
	}
	if r.Minimum {
		args = append(args, "--agent", AgyMinimumAgentName)
	}
	args = append(args, r.Flags...)
	return Plan{Args: args, SystemPrompt: r.SystemPrompt}, nil
}
