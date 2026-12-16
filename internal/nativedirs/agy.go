package nativedirs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/xhcz/sessionman/internal/agentparams"
)

// ResolveAgyLaunch composes the launch's own shadow and effective MCP servers.
// The same MCP snapshot selects the minimum profile and ACP session parameters.
func ResolveAgyLaunch(dirs Dirs, request agentparams.Request, transport agentparams.Transport) (*AgentDirs, error) {
	ad, err := resolveAgy(dirs, request, transport, true)
	if err != nil {
		return nil, err
	}
	return ad, ad.bindShadow("agy", dirs.ConfigDir)
}

func resolveAgy(dirs Dirs, request agentparams.Request, transport agentparams.Transport, launch bool) (*AgentDirs, error) {
	native := NativeRoot("agy", "")
	nativeAppData := nativeSessionRoots("agy", "")[0]
	configSource := filepath.Join(native, "config")
	ad := &AgentDirs{
		Env: map[string]string{}, NativeHome: native, ConfigDir: configSource,
		AppDataDir: nativeAppData, SessionRoots: []string{nativeAppData},
	}
	geminiDir := native
	if launch || dirs.ConfigDir != "" {
		geminiDir = filepath.Join(ad.useShadow("agy"), ".gemini")
		ad.Args = append(ad.Args, "--gemini_dir="+geminiDir)
		ad.ConfigDir = filepath.Join(geminiDir, "config")
		ad.GenHome = geminiDir
		hook, err := loadHookMount(dirs)
		if err != nil {
			return nil, err
		}
		if dirs.ConfigDir != "" {
			configSource = filepath.Join(dirs.ConfigDir, "agy", "config")
			ad.linkConfig(ad.ConfigDir, configSource, []configEntry{
				{"settings.json", false}, {"skills", true}, {"rules", true},
			}, true)
			if err := mountUnifiedSkills(ad, dirs, ad.ConfigDir, configSource, "config/skills"); err != nil {
				return nil, err
			}
			if err := mountUnifiedMCP(ad, "agy", dirs, ad.ConfigDir, configSource); err != nil {
				return nil, err
			}
		} else {
			executable, err := os.Executable()
			if err != nil {
				return nil, err
			}
			hook = &hookMount{executable: executable}
			if err := ad.linkAgyNative(geminiDir, native); err != nil {
				return nil, err
			}
		}
		includeNative := request.UserConfig == nil || *request.UserConfig
		builtin := transport != agentparams.ACP && agentparams.BuiltinMCPEnabled()
		if err := ad.projectAgyMCP(configSource, request.MCP, includeNative, transport == agentparams.ACP); err != nil {
			return nil, err
		}
		_, overridden := ad.MCP.Servers["sessionman"]
		builtin = builtin && !overridden
		if builtin {
			ad.MCP = agentparams.MergeMCP(ad.MCP, agentparams.MCPConfig{Servers: map[string]agentparams.MCPServer{
				"sessionman": {Command: hook.executable, Args: []string{"mcp", "__agy_serve"}, Builtin: true},
			}})
		}
		role := transport == "" || (transport == agentparams.Interactive && request.SystemPrompt != "")
		if err := hook.mountAgy(ad, geminiDir, role, builtin); err != nil {
			return nil, err
		}
		if request.Minimum || !launch {
			name, content := agyMinimumAgent(len(ad.MCP.Servers) > 0)
			ad.generate(geminiDir, filepath.Join("config", "agents", name), content)
		}
	}

	if dirs.SessionDir != "" {
		ad.AppDataDir = filepath.Join(dirs.SessionDir, "agy")
		ad.SessionRoots = []string{ad.AppDataDir}
		ad.Limitation = "agy: CLI settings.json lives with the session dir"
	}
	if dirs.SessionDir != "" || geminiDir != native {
		rel, err := filepath.Rel(geminiDir, ad.AppDataDir)
		if err != nil {
			return nil, fmt.Errorf("agy --app_data_dir cannot be expressed relative to gemini_dir %s: %w", geminiDir, err)
		}
		ad.Args = append(ad.Args, "--app_data_dir="+rel)
	}
	return ad, nil
}

func (ad *AgentDirs) linkAgyNative(geminiDir, native string) error {
	for rel, excluded := range map[string]map[string]bool{
		"":               {"config": true, "antigravity-cli": true},
		"config":         {"agents": true, "plugins": true, "mcp_config.json": true},
		"config/agents":  {agentparams.AgyMinimumName(false) + ".md": true, agentparams.AgyMinimumName(true) + ".md": true},
		"config/plugins": {"sessionman": true},
	} {
		entries, err := os.ReadDir(filepath.Join(native, rel))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !excluded[entry.Name()] {
				ad.Symlinks = append(ad.Symlinks, Symlink{
					Link: filepath.Join(geminiDir, rel, entry.Name()), Target: filepath.Join(native, rel, entry.Name()),
				})
			}
		}
	}
	return nil
}

func (ad *AgentDirs) projectAgyMCP(source string, explicit agentparams.MCPConfig, includeNative, acp bool) error {
	root := map[string]json.RawMessage{}
	native := map[string]json.RawMessage{}
	path := filepath.Join(source, "mcp_config.json")
	if includeNative {
		data, err := os.ReadFile(path)
		if err == nil && len(bytes.TrimSpace(data)) > 0 {
			if err := json.Unmarshal(data, &root); err != nil || root == nil {
				return fmt.Errorf("invalid AGY MCP config %s", path)
			}
			if raw := root["mcpServers"]; raw != nil {
				if err := json.Unmarshal(raw, &native); err != nil {
					return fmt.Errorf("invalid AGY mcpServers in %s", path)
				}
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	managed := ad.MCP
	ad.MCP = agentparams.MCPConfig{Servers: map[string]agentparams.MCPServer{}}
	files := map[string]json.RawMessage{}
	for name, raw := range native {
		var server struct {
			agentparams.MCPServer
			Disabled bool   `json:"disabled"`
			HTTPURL  string `json:"httpUrl"`
		}
		if err := json.Unmarshal(raw, &server); err != nil || server.Disabled || string(raw) == "null" {
			continue
		}
		if server.HTTPURL != "" {
			server.URL, server.Type = server.HTTPURL, "http"
		}
		if server.Command != "" || server.URL != "" {
			ad.MCP.Servers[name] = server.MCPServer
			if acp {
				continue // Forward the entry once, through ACP.
			}
		}
		files[name] = raw
	}
	mounted := agentparams.MergeMCP(managed)
	for name := range mounted.Servers {
		if _, exists := native[name]; exists && name != "sessionman" {
			delete(mounted.Servers, name)
		}
	}
	for name, server := range explicit.Servers {
		_, nativeExists := ad.MCP.Servers[name]
		_, managedExists := mounted.Servers[name]
		if server.Builtin && (nativeExists || managedExists) {
			continue
		}
		if mounted.Servers == nil {
			mounted.Servers = map[string]agentparams.MCPServer{}
		}
		mounted.Servers[name] = server
	}
	for name, server := range mounted.Servers {
		server.Env = agentparams.MCPEnvironment(server)
		server.EnvPassthrough = nil
		ad.MCP.Servers[name] = server
		delete(files, name)
		if !acp {
			raw, err := json.Marshal(server)
			if err != nil {
				return err
			}
			files[name] = raw
		}
	}
	// Preserve additional native settings and entries outside the ACP schema.
	if len(files) > 0 || len(root) > 0 {
		raw, err := json.Marshal(files)
		if err != nil {
			return err
		}
		root["mcpServers"] = raw
		content, err := json.MarshalIndent(root, "", "  ")
		if err != nil {
			return err
		}
		ad.generate(ad.GenHome, "config/mcp_config.json", content)
	}
	return nil
}
