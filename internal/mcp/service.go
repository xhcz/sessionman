package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pelletier/go-toml/v2"
	"github.com/tailscale/hujson"
	"github.com/xhcz/sessionman/internal/inventory"
	"github.com/xhcz/sessionman/internal/nativedirs"
)

type Service struct{ Home, Project string }

func (s Service) List() inventory.Result {
	sources := []inventory.Source{}
	for _, scope := range []string{"project", "user"} {
		base := s.Project
		if scope == "user" {
			base = s.Home
		}
		candidates := []struct{ path, agent, format string }{
			{filepath.Join(base, ".mcp.json"), "claude", "json"},
			{filepath.Join(base, ".codex", "config.toml"), "codex", "toml"},
		}
		agyBase := filepath.Join(base, ".agents")
		if scope == "user" {
			agyBase = inventory.UserDirectory(base, "agy")
		}
		candidates = append(candidates, struct{ path, agent, format string }{filepath.Join(agyBase, "mcp_config.json"), "agy", "json"})
		plugins, _ := filepath.Glob(filepath.Join(agyBase, "plugins", "*", "mcp_config.json"))
		for _, path := range plugins {
			candidates = append(candidates, struct{ path, agent, format string }{path, "agy", "json"})
		}
		if scope == "project" {
			for _, parent := range inventory.ProjectDirectories(s.Project)[1:] {
				candidates = append(candidates, struct{ path, agent, format string }{filepath.Join(parent, ".codex", "config.toml"), "codex", "toml"})
			}
			candidates = append(candidates, struct{ path, agent, format string }{filepath.Join(base, "config.toml"), "codex", "toml"})
		}

		if scope == "user" {
			for index := range candidates {
				candidate := &candidates[index]
				switch candidate.agent {
				case "claude":
					candidate.path = nativedirs.ClaudeJSONPath(base)
				case "codex":
					candidate.path = filepath.Join(inventory.UserDirectory(base, "codex"), "config.toml")
				}
			}
		}
		for _, candidate := range candidates {
			content, err := os.ReadFile(candidate.path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			source := inventory.Source{Scope: scope, Path: inventory.Physical(candidate.path), Agents: []string{candidate.agent}, Status: "ok"}
			if err != nil {
				source.Path = candidate.path
				source.Status = "failed"
				source.Error = err.Error()
				sources = append(sources, source)
				continue
			}
			var names []string
			if candidate.format == "json" || candidate.format == "jsonc" {
				if candidate.format == "jsonc" {
					content, err = hujson.Standardize(content)
				}
				var root map[string]json.RawMessage
				if err == nil {
					err = json.Unmarshal(content, &root)
				}
				if err == nil {
					var servers map[string]json.RawMessage
					key := "mcpServers"
					if data, ok := root[key]; ok {
						err = json.Unmarshal(data, &servers)
					}
					for name := range servers {
						names = append(names, name)
					}
					// Claude stores local project entries in the user configuration, keyed by absolute project path.
					if candidate.agent == "claude" && scope == "user" && err == nil {
						var projects map[string]struct {
							Servers map[string]json.RawMessage `json:"mcpServers"`
						}
						if data, ok := root["projects"]; ok {
							err = json.Unmarshal(data, &projects)
							if err == nil {
								if project, ok := projects[filepath.Clean(s.Project)]; ok {
									local := inventory.Source{Scope: "project", Path: source.Path, Agents: source.Agents, Status: "ok"}
									for name := range project.Servers {
										local.Resources = append(local.Resources, resource(name, source.Path, candidate.agent, candidate.path))
									}
									sources = append(sources, local)
								}
							}
						}
					}
				}
			} else {
				names, err = tomlNames(content)
			}
			if err != nil {
				source.Status = "failed"
				source.Error = err.Error()
			}
			for _, name := range names {
				source.Resources = append(source.Resources, resource(name, source.Path, candidate.agent, candidate.path))
			}
			sources = append(sources, source)
		}
	}
	for _, agent := range []string{"dsh", "pi"} {
		sources = append(sources, inventory.Source{Scope: "user", Path: agent + " MCP discovery", Agents: []string{agent}, Status: "unsupported"})
	}
	sources = append(sources, inventory.Source{Scope: "user", Path: "AX MCP common configuration (no defined storage contract)", Status: "unsupported"})
	for _, agent := range []string{"agy", "claude", "codex"} {
		path := agent + " dynamic/plugin/managed/CLI MCP sources"
		if agent == "agy" {
			path = "agy runtime/managed/CLI MCP sources"
		}
		sources = append(sources, inventory.Source{Scope: "user", Path: path, Agents: []string{agent}, Status: "unsupported", Error: "Runtime and managed sources are not inspected"})
	}
	return inventory.Normalize(sources)
}
func resource(name, path, agent, projection string) inventory.Resource {
	item := inventory.Resource{Name: name, Path: path, Agents: []string{agent}, Evidence: inventory.Configured()}
	if projection != path {
		item.Projections = []inventory.Projection{{Path: projection, Agents: []string{agent}}}
	}
	return item
}

func tomlNames(content []byte) ([]string, error) {
	var root struct {
		Servers map[string]map[string]any `toml:"mcp_servers"`
	}
	if err := toml.Unmarshal(content, &root); err != nil {
		return nil, fmt.Errorf("parse MCP TOML: %w", err)
	}
	names := []string{}
	for name := range root.Servers {
		names = append(names, name)
	}
	return names, nil
}
