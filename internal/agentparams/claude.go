package agentparams

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// claudeMCP combines configured stdio servers and native flags in precedence order.
// Native entries stay raw so transports other than stdio still work.
func claudeMCP(r Request) ([]string, []byte, bool, error) {
	servers := claudeMCPEntries(r.MCP)
	builtin := r.MCP.Servers["sessionman"].Builtin
	var flags []string
	hasConfig := len(servers) > 0
	for i := 0; i < len(r.Flags); i++ {
		flag, value, inline := strings.Cut(r.Flags[i], "=")
		if flag == "--" {
			flags = append(flags, r.Flags[i:]...)
			break
		}
		if flag != "--mcp-config" {
			flags = append(flags, r.Flags[i])
			continue
		}
		hasConfig = true
		if !inline {
			i++
			if i == len(r.Flags) || strings.HasPrefix(r.Flags[i], "--") {
				return nil, nil, false, fmt.Errorf("--mcp-config requires a value")
			}
			value = r.Flags[i]
		}
		for {
			entries, err := readClaudeMCP(r.Cwd, value)
			if err != nil {
				return nil, nil, false, err
			}
			for name, server := range entries {
				servers[name] = server
				if name == "sessionman" {
					builtin = false
				}
			}
			// Claude accepts several space-separated configs under one flag.
			if i+1 == len(r.Flags) || strings.HasPrefix(r.Flags[i+1], "-") {
				break
			}
			i++
			value = r.Flags[i]
		}
	}
	if !hasConfig {
		return flags, nil, false, nil
	}
	content, err := json.Marshal(map[string]any{"mcpServers": servers})
	return flags, content, builtin, err
}

func readClaudeMCP(cwd, value string) (map[string]json.RawMessage, error) {
	raw := []byte(value)
	if !strings.HasPrefix(strings.TrimSpace(value), "{") {
		path := value
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		var err error
		raw, err = os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read Claude MCP config: %w", err)
		}
	}
	var config struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return nil, fmt.Errorf("invalid Claude MCP config JSON")
	}
	return config.Servers, nil
}

func buildClaude(t Transport, r Request) (Plan, error) {
	if t != Interactive && t != Stream && t != Exec {
		return unsupported("claude", t, "transport")
	}
	if err := requireUUID("Claude resume", r.Session); err != nil {
		return Plan{}, err
	}
	args := []string{}
	if t == Stream {
		args = append(args, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose")
	} else if t == Exec {
		args = append(args, "-p", "--output-format", "stream-json", "--verbose")
	}
	if r.Session != "" {
		args = append(args, "--resume", r.Session)
	}
	if r.Mode == ModeYolo {
		args = append(args, "--dangerously-skip-permissions")
	}
	if r.UserConfig != nil && !*r.UserConfig {
		args = append(args, "--setting-sources", "project,local")
	}
	if r.Minimum {
		args = append(args, "--tools", "Bash,Read,Edit,Write,Glob,Grep,Agent")
	}
	if r.Effort != "" {
		args = append(args, "--effort", r.Effort)
	}
	if r.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", r.SystemPrompt)
	}
	flags, config, builtin, err := claudeMCP(r)
	if err != nil {
		return Plan{}, err
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	if builtin {
		args = append(args, "--allowedTools", "mcp__sessionman__StartExternalSubagent", "mcp__sessionman__SendExternalSubagentMessage", "mcp__sessionman__StopExternalSubagent", "mcp__sessionman__ListExternalSubagentSessions", "mcp__sessionman__TrimExternalSubagent")
		if t == Stream {
			args = append(args, "mcp__sessionman__MessageHost")
		}
	}
	plan := Plan{Args: append(args, flags...), ClaudeMCP: config}
	if t == Stream {
		plan.Executable, plan.Session = "claude", r.Session
	}
	return plan, nil
}
