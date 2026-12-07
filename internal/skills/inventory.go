package skills

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xhcz/sessionman/internal/inventory"
	"github.com/xhcz/sessionman/internal/nativedirs"
)

type skillRoot struct {
	path      string
	agents    []string
	preferred bool
}

func (s Service) Inventory() inventory.Result {
	sources := []inventory.Source{}
	for _, scope := range []string{"project", "user"} {
		base := s.Project
		agentsSkillsRoot := filepath.Join(base, ".agents", "skills")
		if scope == "user" {
			base = s.Home
			agentsSkillsRoot = filepath.Join(nativedirs.FromEnv().EffectiveAgentsDir(base), "skills")
		}
		roots := []skillRoot{
			{agentsSkillsRoot, []string{"codex", "dsh", "pi"}, true},
			{filepath.Join(base, ".claude", "skills"), []string{"claude"}, false},
			{filepath.Join(base, ".codex", "skills"), []string{"codex"}, false},
		}
		if scope == "project" {
			roots[0].agents = append(roots[0].agents, "agy")
		}
		if scope == "user" {
			roots = append(roots, skillRoot{filepath.Join(base, ".gemini", "skills"), []string{"agy"}, false}, skillRoot{filepath.Join(base, ".gemini", "antigravity-cli", "skills"), []string{"agy"}, false}, skillRoot{filepath.Join(inventory.UserDirectory(base, "agy"), "skills"), []string{"agy"}, false})
		}
		agyBase := filepath.Join(base, ".agents")
		if scope == "user" {
			agyBase = inventory.UserDirectory(base, "agy")
		}
		pluginRoots, _ := filepath.Glob(filepath.Join(agyBase, "plugins", "*", "skills"))
		for _, path := range pluginRoots {
			roots = append(roots, skillRoot{path, []string{"agy"}, false})
		}
		dshBase := filepath.Join(base, ".dsh")
		if scope == "user" {
			dshBase = nativedirs.NativeRoot("dsh", base)
		}
		roots = append(roots, skillRoot{filepath.Join(dshBase, "skills"), []string{"dsh"}, false})
		if scope == "user" {
			roots = append(roots, skillRoot{filepath.Join(base, ".pi", "agent", "skills"), []string{"pi"}, false})
		} else {
			roots = append(roots, skillRoot{filepath.Join(base, ".pi", "skills"), []string{"pi"}, false})
		}

		if scope == "user" {
			codexBase := inventory.UserDirectory(base, "codex")
			roots[2].path = filepath.Join(codexBase, "skills")
			roots = append(roots, skillRoot{filepath.Join(codexBase, "skills", ".system"), []string{"codex"}, false})
			if value := os.Getenv("DSH_AGENTS_HOME"); value != "" {
				roots[0].agents = []string{"codex", "pi"}
				roots = append(roots, skillRoot{filepath.Join(value, "skills"), []string{"dsh"}, false})
			}
		} else {
			ancestors := inventory.ProjectDirectories(s.Project)
			for _, parent := range ancestors[1:] {
				roots = append(roots, skillRoot{filepath.Join(parent, ".agents", "skills"), []string{"codex", "pi"}, true}, skillRoot{filepath.Join(parent, ".codex", "skills"), []string{"codex"}, false})
			}
			if len(ancestors) > 0 {
				root := ancestors[len(ancestors)-1]
				if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
					for i := range roots {
						if roots[i].path == filepath.Join(base, ".dsh", "skills") {
							roots[i].path = filepath.Join(root, ".dsh", "skills")
						}
					}
					if root != s.Project {
						roots[0].agents = []string{"codex", "pi"}
						roots = append(roots, skillRoot{filepath.Join(root, ".agents", "skills"), []string{"dsh"}, true})
					}
				}
			}
		}

		if scope == "user" {
			for index := range roots {
				root := &roots[index]
				switch root.path {
				case filepath.Join(base, ".claude", "skills"):
					if claudeDir := inventory.UserDirectory(base, "claude"); claudeDir != filepath.Join(base, ".claude") {
						root.path = filepath.Join(claudeDir, "skills")
					}
				case filepath.Join(base, ".pi", "agent", "skills"):
					root.path = filepath.Join(inventory.UserDirectory(base, "pi"), "skills")
				}
			}
		}
		for _, root := range roots {
			source := inventory.Source{Scope: scope, Path: inventory.Physical(root.path), Agents: root.agents, Preferred: root.preferred, Status: "ok"}
			seen := map[string]bool{}
			var visit func(string, bool)
			visit = func(path string, top bool) {
				physical := inventory.Physical(path)
				if seen[physical] {
					return
				}
				seen[physical] = true
				defer delete(seen, physical)
				entries, err := os.ReadDir(path)
				if errors.Is(err, os.ErrNotExist) && top {
					return
				}
				if err != nil {
					failed := source
					failed.Path = path
					failed.Status = "failed"
					failed.Error = err.Error()
					sources = append(sources, failed)
					return
				}
				if !top {
					if _, err := os.Stat(filepath.Join(path, "SKILL.md")); err == nil {
						metadata, err := readMetadata(path)
						if err == nil && metadata.Description == "" {
							err = fmt.Errorf("skill description is required: %s", path)
						}
						if err == nil && metadata.Name == "" {
							metadata.Name = filepath.Base(path)
						}
						if err != nil {
							failed := source
							failed.Path = path
							failed.Status = "failed"
							failed.Error = err.Error()
							sources = append(sources, failed)
							return
						}
						agents := []string{}
						relative, _ := filepath.Rel(root.path, path)
						for _, agent := range root.agents {
							if agent == "dsh" && strings.Contains(relative, string(filepath.Separator)) {
								continue
							}
							agents = append(agents, agent)
						}
						if len(agents) == 0 {
							return
						}
						item := inventory.Resource{Name: metadata.Name, Description: metadata.Description, Path: physical, Agents: agents, Evidence: inventory.Configured()}
						if filepath.Clean(path) != physical {
							item.Projections = []inventory.Projection{{Path: path, Agents: agents}}
						}
						block := source
						block.Path = filepath.Dir(physical)
						if relative, err := filepath.Rel(source.Path, physical); err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
							block.Path = source.Path
						}
						block.Resources = []inventory.Resource{item}
						block.Preferred = root.preferred && block.Path == inventory.Physical(root.path)
						sources = append(sources, block)
						return
					} else if !errors.Is(err, os.ErrNotExist) {
						failed := source
						failed.Path = path
						failed.Status = "failed"
						failed.Error = err.Error()
						sources = append(sources, failed)
						return
					}
				}
				count := len(sources)
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), ".") {
						continue
					}
					child := filepath.Join(path, entry.Name())
					info, err := os.Stat(child)
					if err != nil {
						failed := source
						failed.Path = child
						failed.Status = "failed"
						failed.Error = err.Error()
						sources = append(sources, failed)
						continue
					}
					if info.IsDir() {
						visit(child, false)
					} else if strings.HasSuffix(strings.ToLower(child), ".md") && entry.Name() != "SKILL.md" {
						agents := []string{}
						for _, agent := range root.agents {
							if agent == "dsh" && top || agent == "pi" && (!top || root.path == filepath.Join(inventory.UserDirectory(s.Home, "pi"), "skills") || root.path == filepath.Join(s.Project, ".pi", "skills")) {
								agents = append(agents, agent)
							}
						}
						if len(agents) == 0 {
							continue
						}
						metadata, err := readMetadataFile(child)
						if errors.Is(err, errNoFrontmatter) {
							continue
						}
						if err == nil && metadata.Description == "" {
							err = fmt.Errorf("skill description is required: %s", child)
						}
						if err != nil {
							failed := source
							failed.Path = child
							failed.Status = "failed"
							failed.Error = err.Error()
							sources = append(sources, failed)
							continue
						}
						if metadata.Name == "" {
							metadata.Name = strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
						}
						actual := inventory.Physical(child)
						item := inventory.Resource{Name: metadata.Name, Description: metadata.Description, Path: actual, Agents: agents, Evidence: inventory.Configured()}
						if actual != child {
							item.Projections = []inventory.Projection{{Path: child, Agents: agents}}
						}
						block := source
						block.Path = filepath.Dir(actual)
						block.Resources = []inventory.Resource{item}
						sources = append(sources, block)
					}
				}
				if top && len(sources) == count {
					sources = append(sources, source)
				}
			}
			visit(root.path, true)
		}

	}
	for _, agent := range []string{"agy", "claude", "codex", "dsh", "pi"} {
		path := agent + " dynamic/plugin/package/CLI/settings skill sources"
		if agent == "agy" {
			path = "agy dynamic/package/CLI/settings skill sources"
		}
		sources = append(sources, inventory.Source{Scope: "user", Path: path, Agents: []string{agent}, Status: "unsupported", Error: "Only documented filesystem roots are inventoried; custom settings, runtime and package sources are not inspected"})
	}
	return inventory.Normalize(sources)
}
