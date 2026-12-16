package agentparams

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
)

type MCPServer struct {
	Type           string            `json:"type,omitempty"`
	URL            string            `json:"url,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	Command        string            `json:"command,omitempty"`
	Args           []string          `json:"args,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	Builtin        bool              `json:"-"`
	EnvPassthrough []string          `json:"envPassthrough,omitempty"`
}
type MCPConfig struct {
	Servers map[string]MCPServer `json:"mcpServers"`
}
type AgyMCPServer struct {
	Type    string       `json:"type,omitempty"`
	URL     string       `json:"url,omitempty"`
	Headers *[]AgyMCPEnv `json:"headers,omitempty"`
	Name    string       `json:"name"`
	Command string       `json:"command,omitempty"`
	Args    *[]string    `json:"args,omitempty"`
	Env     *[]AgyMCPEnv `json:"env,omitempty"`
}
type AgyMCPEnv struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// BuiltinMCPEnabled controls automatic mounts of the local SessionMan server.
func BuiltinMCPEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("SM_DISABLE_BUILTIN_MCP"))) {
	case "1", "true", "on", "yes":
		return false
	default:
		return true
	}
}

// MergeMCP gives each later config precedence over an earlier server of the same name.
func MergeMCP(configs ...MCPConfig) MCPConfig {
	var merged MCPConfig
	for _, config := range configs {
		for name, server := range config.Servers {
			if merged.Servers == nil {
				merged.Servers = map[string]MCPServer{}
			}
			merged.Servers[name] = server
		}
	}
	return merged
}

func serverNames(m MCPConfig) []string {
	names := make([]string, 0, len(m.Servers))
	for name := range m.Servers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// MCPEnvironment resolves passthrough values before applying explicit values.
func MCPEnvironment(server MCPServer) map[string]string {
	env := map[string]string{}
	for _, key := range server.EnvPassthrough {
		if value, ok := os.LookupEnv(key); ok {
			env[key] = value
		}
	}
	for key, value := range server.Env {
		env[key] = value
	}
	return env
}

func AgyMCPServers(config MCPConfig) []AgyMCPServer {
	result := make([]AgyMCPServer, 0, len(config.Servers))
	for _, name := range serverNames(config) {
		server := config.Servers[name]
		if server.Command == "" && server.URL != "" {
			kind := server.Type
			if kind == "" {
				kind = "http"
			}
			headers := make([]AgyMCPEnv, 0, len(server.Headers))
			for _, key := range sortedKeys(server.Headers) {
				headers = append(headers, AgyMCPEnv{Name: key, Value: server.Headers[key]})
			}
			result = append(result, AgyMCPServer{Name: name, Type: kind, URL: server.URL, Headers: &headers})
			continue
		}
		env := MCPEnvironment(server)
		args := append([]string{}, server.Args...)
		values := []AgyMCPEnv{}
		for _, key := range sortedKeys(env) {
			values = append(values, AgyMCPEnv{Name: key, Value: env[key]})
		}
		result = append(result, AgyMCPServer{Name: name, Command: server.Command, Args: &args, Env: &values})
	}
	return result
}

// ClaudeMCPJSON renders MCPConfig as a Claude --mcp-config JSON string.
func ClaudeMCPJSON(m MCPConfig) (string, error) {
	raw, err := json.Marshal(map[string]any{"mcpServers": claudeMCPEntries(m)})
	return string(raw), err
}

func claudeMCPEntries(m MCPConfig) map[string]any {
	servers := map[string]any{}
	for _, name := range serverNames(m) {
		s := m.Servers[name]
		entry := map[string]any{"type": "stdio", "command": s.Command}
		if len(s.Args) > 0 {
			entry["args"] = s.Args
		}
		if len(s.Env)+len(s.EnvPassthrough) > 0 {
			env := map[string]string{}
			for _, key := range s.EnvPassthrough {
				env[key] = "${" + key + ":-}"
			}
			for key, value := range s.Env {
				env[key] = value
			}
			entry["env"] = env
		}
		servers[name] = entry
	}
	return servers
}
func codexMCPArgs(m MCPConfig) []string {
	var args []string
	for _, name := range serverNames(m) {
		server := m.Servers[name]
		command, _ := json.Marshal(server.Command)
		table := []string{"command = " + string(command)}
		if len(server.Args) > 0 {
			raw, _ := json.Marshal(server.Args)
			table = append(table, "args = "+string(raw))
		}
		if len(server.Env) > 0 {
			fields := make([]string, 0, len(server.Env))
			for _, key := range sortedKeys(server.Env) {
				envKey, _ := json.Marshal(key)
				value, _ := json.Marshal(server.Env[key])
				fields = append(fields, string(envKey)+" = "+string(value))
			}
			table = append(table, "env = {"+strings.Join(fields, ", ")+"}")
		}
		if len(server.EnvPassthrough) > 0 {
			raw, _ := json.Marshal(server.EnvPassthrough)
			table = append(table, "env_vars = "+string(raw))
		}
		args = append(args, "-c", "mcp_servers."+name+"={"+strings.Join(table, ", ")+"}")
	}
	return args
}

// CodexMCPConfig renders MCPConfig as a Codex mcp_servers table map.
func CodexMCPConfig(m MCPConfig) map[string]any {
	servers := map[string]any{}
	for _, name := range serverNames(m) {
		s := m.Servers[name]
		entry := map[string]any{"command": s.Command}
		if len(s.Args) > 0 {
			entry["args"] = s.Args
		}
		if len(s.Env) > 0 {
			entry["env"] = s.Env
		}
		if len(s.EnvPassthrough) > 0 {
			entry["env_vars"] = s.EnvPassthrough
		}
		servers[name] = entry
	}
	return servers
}
