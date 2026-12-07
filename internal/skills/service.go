package skills

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strings"

	"github.com/xhcz/sessionman/internal/fslink"
	"github.com/xhcz/sessionman/internal/inventory"
	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/runtime"
	"gopkg.in/yaml.v3"
)

type Scope string

const (
	ScopeUser    Scope = "user"
	ScopeProject Scope = "project"
)

var errNoFrontmatter = errors.New("SKILL.md must begin with YAML frontmatter")

var skillNamePattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

type Skill struct {
	Name        string   `json:"name" yaml:"name"`
	Description string   `json:"description" yaml:"description"`
	Scope       Scope    `json:"scope" yaml:"scope"`
	Source      string   `json:"source" yaml:"source"`
	Origin      string   `json:"origin" yaml:"origin"`
	Path        string   `json:"path" yaml:"path"`
	Enabled     bool     `json:"enabled" yaml:"enabled"`
	Agents      []string `json:"agents" yaml:"agents"`
}

type AgentSupport struct {
	Agent     string `json:"agent" yaml:"agent"`
	Supported bool   `json:"supported" yaml:"supported"`
}

type ListResult struct {
	Sources []inventory.Source `json:"sources" yaml:"sources"`
	Skills  []Skill            `json:"skills" yaml:"skills"`
	Agents  []AgentSupport     `json:"agents" yaml:"agents"`
}

type InstallOptions struct {
	Source string
	Path   string
	Scope  Scope
	DryRun bool
}

type InstallPlan struct {
	Source        string   `json:"source" yaml:"source"`
	SourceType    string   `json:"source_type" yaml:"source_type"`
	Subpath       string   `json:"subpath,omitempty" yaml:"subpath,omitempty"`
	Scope         Scope    `json:"scope" yaml:"scope"`
	Name          string   `json:"name,omitempty" yaml:"name,omitempty"`
	Destination   string   `json:"destination,omitempty" yaml:"destination,omitempty"`
	Projection    string   `json:"claude_projection,omitempty" yaml:"claude_projection,omitempty"`
	AgyProjection string   `json:"agy_projection,omitempty" yaml:"agy_projection,omitempty"`
	Agents        []string `json:"agents" yaml:"agents"`
	WillValidate  bool     `json:"will_validate" yaml:"will_validate"`
}

type Service struct {
	Home       string
	Project    string
	Runner     runtime.Runner
	TempParent string
}

type originRecord struct {
	Source string `yaml:"source"`
	Origin string `yaml:"origin"`
}

func New(runner runtime.Runner) Service {
	home, _ := os.UserHomeDir()
	project, _ := os.Getwd()
	return Service{Home: home, Project: project, Runner: runner}
}

func (s Service) List() (ListResult, error) {
	result := s.Inventory()
	items := []Skill{}
	for _, source := range result.Sources {
		for _, item := range source.Resources {
			items = append(items, Skill{Name: item.Name, Description: item.Description, Scope: Scope(source.Scope), Source: "filesystem", Origin: item.Path, Path: item.Path, Enabled: true, Agents: item.Agents})
		}
	}
	// Origin records describe installation provenance, not discovery identity.
	for i := range items {
		records, err := readOrigins(filepath.Dir(items[i].Path))
		if err == nil {
			if record, ok := records[items[i].Name]; ok {
				items[i].Source, items[i].Origin = record.Source, record.Origin
			}
		}
	}
	return ListResult{Skills: items, Agents: supportMatrix(), Sources: result.Sources}, nil
}

func (s Service) Show(name string) (Skill, error) {
	result, err := s.List()
	if err != nil {
		return Skill{}, err
	}
	var matches []Skill
	for _, item := range result.Skills {
		if item.Name == name {
			matches = append(matches, item)
		}
	}
	if len(matches) == 0 {
		return Skill{}, fmt.Errorf("skill %q is not installed", name)
	}
	if len(matches) > 1 {
		return Skill{}, fmt.Errorf("skill %q is ambiguous; use skill show with --scope and --source", name)
	}
	return matches[0], nil
}

func (s Service) Install(ctx context.Context, options InstallOptions) (InstallPlan, error) {
	if options.Scope == "" {
		options.Scope = ScopeProject
	}
	if options.Scope != ScopeUser && options.Scope != ScopeProject {
		return InstallPlan{}, fmt.Errorf("invalid skill scope %q; expected user or project", options.Scope)
	}
	if options.Source == "" {
		return InstallPlan{}, errors.New("skill source is required")
	}
	plan := InstallPlan{Source: options.Source, Subpath: options.Path, Scope: options.Scope, Agents: []string{"agy", "claude", "codex", "pi"}, WillValidate: true}
	root, sourceType, cleanup, err := s.resolveSource(ctx, options.Source, options.Path)
	if err != nil {
		return plan, err
	}
	defer cleanup()
	plan.SourceType = sourceType
	metadata, err := validate(root)
	if err != nil {
		return plan, err
	}
	plan.Name = metadata.Name
	canonicalRoot, claudeRoot := s.roots(options.Scope)
	plan.Destination = filepath.Join(canonicalRoot, metadata.Name)
	plan.Projection = filepath.Join(claudeRoot, metadata.Name)
	if options.Scope == ScopeUser {
		if dirs := nativedirs.FromEnv(); dirs.ConfigDir != "" {
			plan.AgyProjection = filepath.Join(dirs.ConfigDir, "agy", "config", "skills", metadata.Name)
		} else {
			plan.AgyProjection = filepath.Join(s.Home, ".gemini", "config", "skills", metadata.Name)
		}
	}
	paths := []string{plan.Destination, plan.Projection}
	if plan.AgyProjection != "" {
		paths = append(paths, plan.AgyProjection)
	}
	if err := ensureAvailable(paths...); err != nil {
		return plan, err
	}
	if options.DryRun {
		return plan, nil
	}
	if err := os.MkdirAll(canonicalRoot, 0o755); err != nil {
		return plan, fmt.Errorf("create canonical skill directory: %w", err)
	}
	staging, err := os.MkdirTemp(canonicalRoot, ".sessionman-install-")
	if err != nil {
		return plan, fmt.Errorf("create skill staging directory: %w", err)
	}
	defer os.RemoveAll(staging)
	if err := copyDirectory(root, staging); err != nil {
		return plan, err
	}
	if err := os.Rename(staging, plan.Destination); err != nil {
		return plan, fmt.Errorf("install skill %s: %w", metadata.Name, err)
	}
	if err := os.MkdirAll(claudeRoot, 0o755); err != nil {
		_ = os.RemoveAll(plan.Destination)
		return plan, fmt.Errorf("create Claude skill directory: %w", err)
	}
	if err := fslink.Create(plan.Destination, plan.Projection); err != nil {
		_ = os.RemoveAll(plan.Destination)
		return plan, fmt.Errorf("create Claude skill projection: %w", err)
	}
	if plan.AgyProjection != "" {
		if err := os.MkdirAll(filepath.Dir(plan.AgyProjection), 0755); err != nil {
			_ = os.Remove(plan.Projection)
			_ = os.RemoveAll(plan.Destination)
			return plan, err
		}
		if err := fslink.Create(plan.Destination, plan.AgyProjection); err != nil {
			_ = os.Remove(plan.Projection)
			_ = os.RemoveAll(plan.Destination)
			return plan, fmt.Errorf("create agy skill projection: %w", err)
		}
	}
	origin := options.Source
	if sourceType == "local" {
		origin, _ = filepath.Abs(root)
	} else if options.Path != "" {
		origin += "#" + filepath.ToSlash(options.Path)
	}
	if err := writeOrigin(canonicalRoot, metadata.Name, originRecord{Source: sourceType, Origin: origin}); err != nil {
		_ = os.Remove(plan.Projection)
		if plan.AgyProjection != "" {
			_ = os.Remove(plan.AgyProjection)
		}
		_ = os.RemoveAll(plan.Destination)
		return plan, err
	}
	return plan, nil
}

func (s Service) roots(scope Scope) (string, string) {
	if scope == ScopeUser {
		dirs := nativedirs.FromEnv()
		agentsSkills := filepath.Join(dirs.EffectiveAgentsDir(s.Home), "skills")
		if dirs.ConfigDir != "" {
			return agentsSkills, filepath.Join(dirs.ConfigDir, "claude", "skills")
		}
		return agentsSkills, filepath.Join(s.Home, ".claude", "skills")
	}
	return filepath.Join(s.Project, ".agents", "skills"), filepath.Join(s.Project, ".claude", "skills")
}

func (s Service) resolveSource(ctx context.Context, source, subpath string) (string, string, func(), error) {
	localSource := source
	if !filepath.IsAbs(localSource) {
		localSource = filepath.Join(s.Project, localSource)
	}
	if info, err := os.Stat(localSource); err == nil {
		if !info.IsDir() {
			return "", "local", func() {}, fmt.Errorf("skill source %s is not a directory", localSource)
		}
		root := filepath.Join(localSource, filepath.Clean(subpath))
		if subpath == "" {
			root = localSource
		}
		if !isWithin(localSource, root) {
			return "", "local", func() {}, fmt.Errorf("skill subpath %q escapes its source", subpath)
		}
		return root, "local", func() {}, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "local", func() {}, fmt.Errorf("read skill source %s: %w", localSource, err)
	}
	if s.Runner == nil {
		return "", "git", func() {}, errors.New("git skill installation is unavailable")
	}
	temporary, err := os.MkdirTemp(s.TempParent, "sessionman-skill-")
	if err != nil {
		return "", "git", func() {}, fmt.Errorf("create git skill staging directory: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(temporary) }
	result, err := s.Runner.Execute(ctx, runtime.CommandPlan{Executable: "git", Args: []string{"clone", "--depth", "1", "--", source, temporary}}, runtime.ExecuteOptions{})
	if err != nil {
		cleanup()
		return "", "git", func() {}, fmt.Errorf("clone skill source: %w: %s", err, strings.TrimSpace(result.Stderr))
	}
	root := temporary
	if subpath != "" {
		root = filepath.Join(temporary, filepath.Clean(subpath))
	}
	if !isWithin(temporary, root) {
		cleanup()
		return "", "git", func() {}, fmt.Errorf("skill subpath %q escapes its repository", subpath)
	}
	return root, "git", cleanup, nil
}

type metadata struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

func readMetadata(root string) (metadata, error) {
	return readMetadataFile(filepath.Join(root, "SKILL.md"))
}

func readMetadataFile(path string) (metadata, error) {
	file, err := os.Open(path)
	if err != nil {
		return metadata{}, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	if !scanner.Scan() || scanner.Text() != "---" {
		return metadata{}, errNoFrontmatter
	}
	var frontmatter strings.Builder
	foundEnd := false
	for scanner.Scan() {
		if scanner.Text() == "---" {
			foundEnd = true
			break
		}
		frontmatter.WriteString(scanner.Text())
		frontmatter.WriteByte('\n')
	}
	if err := scanner.Err(); err != nil {
		return metadata{}, fmt.Errorf("read SKILL.md: %w", err)
	}
	if !foundEnd {
		return metadata{}, errors.New("SKILL.md frontmatter is not closed")
	}
	var value metadata
	if err := yaml.Unmarshal([]byte(frontmatter.String()), &value); err != nil {
		return metadata{}, fmt.Errorf("parse SKILL.md frontmatter: %w", err)
	}
	return value, nil
}

func validate(root string) (metadata, error) {
	info, err := os.Stat(root)
	if err != nil {
		return metadata{}, fmt.Errorf("read skill source: %w", err)
	}
	if !info.IsDir() {
		return metadata{}, errors.New("skill source is not a directory")
	}
	value, err := readMetadata(root)
	if err != nil {
		return metadata{}, fmt.Errorf("invalid skill: %w", err)
	}
	if len(value.Name) > 64 || !skillNamePattern.MatchString(value.Name) {
		return metadata{}, fmt.Errorf("invalid skill name %q; use lowercase letters, numbers, and single hyphens", value.Name)
	}
	if strings.TrimSpace(value.Description) == "" {
		return metadata{}, errors.New("invalid skill: description is required")
	}
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if fslink.IsLink(entry.Type()) {
			return fmt.Errorf("skill resource %s is a symbolic link", path)
		}
		return nil
	})
	if err != nil {
		return metadata{}, fmt.Errorf("validate skill resources: %w", err)
	}
	return value, nil
}

func ensureAvailable(paths ...string) error {
	for _, path := range paths {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("skill destination already exists: %s", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect skill destination %s: %w", path, err)
		}
	}
	return nil
}

func copyDirectory(source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		input, err := os.Open(path)
		if err != nil {
			return err
		}
		output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
		if err != nil {
			_ = input.Close()
			return err
		}
		_, copyErr := io.Copy(output, input)
		inputCloseErr := input.Close()
		closeErr := output.Close()
		if copyErr != nil {
			return copyErr
		}
		if inputCloseErr != nil {
			return inputCloseErr
		}
		return closeErr
	})
}

func isWithin(parent, child string) bool {
	parentAbsolute, err := filepath.Abs(parent)
	if err != nil {
		return false
	}
	childAbsolute, err := filepath.Abs(child)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(parentAbsolute, childAbsolute)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func appendUnique(values []string, candidates ...string) []string {
	for _, candidate := range candidates {
		found := false
		for _, value := range values {
			if value == candidate {
				found = true
				break
			}
		}
		if !found {
			values = append(values, candidate)
		}
	}
	return values
}

func supportMatrix() []AgentSupport {
	return []AgentSupport{
		{Agent: "agy", Supported: true},
		{Agent: "claude", Supported: true},
		{Agent: "codex", Supported: true},
		{Agent: "dsh", Supported: false},
		{Agent: "pi", Supported: true},
	}
}

func readOrigins(root string) (map[string]originRecord, error) {
	content, err := os.ReadFile(filepath.Join(root, ".sessionman-origins.yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]originRecord{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read skill origins in %s: %w", root, err)
	}
	values := map[string]originRecord{}
	if err := yaml.Unmarshal(content, &values); err != nil {
		return nil, fmt.Errorf("parse skill origins in %s: %w", root, err)
	}
	return values, nil
}

func writeOrigin(root, name string, record originRecord) error {
	values, err := readOrigins(root)
	if err != nil {
		return err
	}
	values[name] = record
	content, err := yaml.Marshal(values)
	if err != nil {
		return fmt.Errorf("encode skill origin: %w", err)
	}
	temporary, err := os.CreateTemp(root, ".sessionman-origins-")
	if err != nil {
		return fmt.Errorf("create skill origin staging file: %w", err)
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err := temporary.Chmod(0o644); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("set skill origin permissions: %w", err)
	}
	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write skill origin: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close skill origin: %w", err)
	}
	destination := filepath.Join(root, ".sessionman-origins.yaml")
	if goruntime.GOOS == "windows" {
		if err := os.Remove(destination); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("replace skill origin: %w", err)
		}
	}
	if err := os.Rename(temporaryName, destination); err != nil {
		return fmt.Errorf("save skill origin: %w", err)
	}
	return nil
}
