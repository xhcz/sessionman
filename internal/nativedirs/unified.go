package nativedirs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/pelletier/go-toml/v2"
)

// mountUnifiedSkills composes <home>/skills with symlinks from:
//  1. <configSource>/skills (agent-specific in C, highest priority)
//  2. <configDir>/skills    (unified skills in C)
//  3. <agentsDir>/skills    (shared user skills: SM_AGENTS_DIR or ~/.agents)
//
// If neither <configDir>/skills nor <agentsDir>/skills contains any entries,
// <home>/skills remains a direct symlink to <configSource>/skills.
func mountUnifiedSkills(ad *AgentDirs, dirs Dirs, skillsParent, configSource, relGenerated string) error {
	if dirs.ConfigDir == "" {
		return nil
	}
	sharedRoots := []string{
		filepath.Join(dirs.ConfigDir, "skills"),
		filepath.Join(dirs.EffectiveAgentsDir(userHome()), "skills"),
	}
	hasShared := false
	for _, root := range sharedRoots {
		entries, err := readSkillEntries(root)
		if err != nil {
			return err
		}
		if len(entries) > 0 {
			hasShared = true
			break
		}
	}
	if !hasShared {
		return nil
	}

	sources := append([]string{filepath.Join(configSource, "skills")}, sharedRoots...)
	merged := map[string]string{}
	for _, root := range sources {
		entries, err := readSkillEntries(root)
		if err != nil {
			return err
		}
		for _, name := range entries {
			if _, exists := merged[name]; !exists {
				merged[name] = filepath.Join(root, name)
			}
		}
	}

	ad.unlink(skillsParent, "skills")
	ad.Generated = append(ad.Generated, relGenerated)
	skillsDir := filepath.Join(skillsParent, "skills")
	names := make([]string, 0, len(merged))
	for name := range merged {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		ad.Symlinks = append(ad.Symlinks, Symlink{
			Link:   filepath.Join(skillsDir, name),
			Target: merged[name],
		})
	}
	return nil
}

func readSkillEntries(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read skills directory %s: %w", dir, err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		names = append(names, entry.Name())
	}
	return names, nil
}

// mountUnifiedMCP reads <configDir>/mcp_config.json and (when SM_AGENTS_DIR is set)
// <agentsDir>/mcp_config.json, projecting their servers into the agent's
// isolated/shadow root without touching native files.
func mountUnifiedMCP(ad *AgentDirs, agent string, dirs Dirs, home, configSource string) error {
	if dirs.ConfigDir == "" {
		return nil
	}
	unified := agentparams.MCPConfig{Servers: map[string]agentparams.MCPServer{}}
	if dirs.AgentsDir != "" {
		cfg, ok, err := readMCPConfigFile(filepath.Join(dirs.AgentsDir, "mcp_config.json"))
		if err != nil {
			return err
		}
		if ok {
			for k, v := range cfg.Servers {
				unified.Servers[k] = v
			}
		}
	}
	cfg, ok, err := readMCPConfigFile(filepath.Join(dirs.ConfigDir, "mcp_config.json"))
	if err != nil {
		return err
	}
	if ok {
		for k, v := range cfg.Servers {
			unified.Servers[k] = v
		}
	}
	ad.MCP = unified
	ad.mcpSource = configSource
	if len(unified.Servers) == 0 {
		return nil
	}

	if agent == "codex" {
		content, err := mergeCodexMCP(filepath.Join(configSource, "config.toml"), unified)
		if err != nil {
			return err
		}
		ad.unlink(home, "config.toml")
		ad.generate(home, "config.toml", content)
	}
	return nil
}

func readMCPConfigFile(path string) (agentparams.MCPConfig, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return agentparams.MCPConfig{}, false, nil
	}
	if err != nil {
		return agentparams.MCPConfig{}, false, fmt.Errorf("read MCP config %s: %w", path, err)
	}
	var cfg agentparams.MCPConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return agentparams.MCPConfig{}, false, fmt.Errorf("parse MCP config %s: %w", path, err)
	}
	for name, server := range cfg.Servers {
		if name == "" || server.Command == "" {
			return agentparams.MCPConfig{}, false, fmt.Errorf("MCP config %s: server %q requires a name and command", path, name)
		}
	}
	return cfg, true, nil
}

func mergeCodexMCP(agentConfigPath string, unified agentparams.MCPConfig) ([]byte, error) {
	root := map[string]any{}
	data, err := os.ReadFile(agentConfigPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read codex config.toml %s: %w", agentConfigPath, err)
	}
	if len(data) > 0 {
		if err := toml.Unmarshal(data, &root); err != nil {
			return nil, fmt.Errorf("parse codex config.toml %s: %w", agentConfigPath, err)
		}
	}
	servers := map[string]any{}
	if existing, ok := root["mcp_servers"].(map[string]any); ok {
		for k, v := range existing {
			servers[k] = v
		}
	}
	for name, server := range agentparams.CodexMCPConfig(unified) {
		if _, exists := servers[name]; !exists || name == "sessionman" {
			servers[name] = server
		}
	}
	root["mcp_servers"] = servers
	out, err := toml.Marshal(root)
	if err != nil {
		return nil, fmt.Errorf("encode codex config.toml: %w", err)
	}
	return out, nil
}

// MountedMCP combines managed servers with the invocation’s explicit servers.
func MountedMCP(agent string, request agentparams.MCPConfig, ad *AgentDirs) agentparams.MCPConfig {
	if ad != nil && (agent == "pi" || agent == "claude") {
		return agentparams.MergeMCP(ad.MCP, request)
	}
	return request
}

func HasSessionManMCP(agent string, ad *AgentDirs) bool {
	if ad != nil {
		if _, ok := ad.MCP.Servers["sessionman"]; ok {
			return true
		}
	}
	switch agent {
	case "codex":
		home := NativeRoot("codex", "")
		if ad != nil && ad.mcpSource != "" {
			home = ad.mcpSource
		}
		var config struct {
			Servers map[string]any `toml:"mcp_servers"`
		}
		raw, err := os.ReadFile(filepath.Join(home, "config.toml"))
		if err == nil && toml.Unmarshal(raw, &config) == nil {
			_, ok := config.Servers["sessionman"]
			return ok
		}
	}
	return false
}
