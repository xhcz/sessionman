package presets

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/xhcz/sessionman/internal/agentparams"
	"gopkg.in/yaml.v3"
)

const FileName = "PRESET.md"

const DefaultOptimalContextTokens = 25000

var NamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

var ErrExists = errors.New("a preset with this name already exists")

type Preset struct {
	Name                 string   `json:"name" yaml:"-"`
	Description          string   `json:"description" yaml:"-"`
	Agent                string   `json:"agent" yaml:"agent"`
	Model                string   `json:"model" yaml:"model"`
	Effort               string   `json:"effort,omitempty" yaml:"effort,omitempty"`
	Mode                 string   `json:"mode,omitempty" yaml:"mode,omitempty"`
	UserConfig           *bool    `json:"user_config,omitempty" yaml:"user_config,omitempty"`
	UnifiedConfig        *bool    `json:"unified_config,omitempty" yaml:"unified_config,omitempty"`
	OptimalContextTokens *int     `json:"optimal_context_tokens,omitempty" yaml:"optimal_context_tokens,omitempty"`
	Flags                []string `json:"flags,omitempty" yaml:"flags,omitempty"`
}

func (p Preset) Equal(o Preset) bool {
	return p.Name == o.Name && p.Description == o.Description && p.Agent == o.Agent && p.Model == o.Model && p.Effort == o.Effort &&
		p.Mode == o.Mode && boolEqual(p.UserConfig, o.UserConfig) && boolEqual(p.UnifiedConfig, o.UnifiedConfig) &&
		intPtrEqual(p.OptimalContextTokens, o.OptimalContextTokens) && slices.Equal(p.Flags, o.Flags)
}

func (p Preset) EffectiveMode() string {
	return agentparams.EffectiveMode(p.Agent, p.Mode)
}

// EffectiveUnifiedConfig reports whether subagents using this preset take over
// the unified config directory C. Defaults to true when omitted.
func (p Preset) EffectiveUnifiedConfig() bool {
	return p.UnifiedConfig == nil || *p.UnifiedConfig
}

// EffectiveOptimalContextTokens returns the configured optimal working context
// token threshold, defaulting to DefaultOptimalContextTokens (25000) when nil.
// A value of 0 means disabled.
func (p Preset) EffectiveOptimalContextTokens() int {
	if p.OptimalContextTokens == nil {
		return DefaultOptimalContextTokens
	}
	return *p.OptimalContextTokens
}

func (p Preset) EffectiveOptimalContextTokensLabel() string {
	if p.OptimalContextTokens == nil {
		return fmt.Sprintf("%d (default)", DefaultOptimalContextTokens)
	}
	if *p.OptimalContextTokens == 0 {
		return "disabled (0)"
	}
	return strconv.Itoa(*p.OptimalContextTokens)
}

// ParseOptimalContextTokensInput parses interactive CLI/TUI input for
// optimal_context_tokens: empty/"default" -> nil (default 25K),
// "0"/"off"/"disable"/"disabled" -> 0 (disabled), integer with optional k/K
// shorthand -> value (or n*1000).
func ParseOptimalContextTokensInput(raw string) (*int, error) {
	s := strings.TrimSpace(raw)
	lower := strings.ToLower(s)
	switch lower {
	case "", "default":
		return nil, nil
	case "0", "off", "disable", "disabled":
		v := 0
		return &v, nil
	}
	mult := 1
	numStr := lower
	if strings.HasSuffix(lower, "k") {
		mult = 1000
		numStr = lower[:len(lower)-1]
	}
	if numStr == "" {
		return nil, fmt.Errorf("invalid optimal context tokens %q; enter a non-negative integer (e.g. 25000, 25k), 0 to disable, or empty for default", raw)
	}
	for i := 0; i < len(numStr); i++ {
		if numStr[i] < '0' || numStr[i] > '9' {
			return nil, fmt.Errorf("invalid optimal context tokens %q; enter a non-negative integer (e.g. 25000, 25k), 0 to disable, or empty for default", raw)
		}
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n < 0 || (mult > 1 && n > math.MaxInt/mult) {
		return nil, fmt.Errorf("invalid optimal context tokens %q: value out of range", raw)
	}
	v := n * mult
	return &v, nil
}

// RolePrompt returns the system-prompt text representing this preset's role,
// or "" when the preset has no description.
func (p Preset) RolePrompt() string {
	if strings.TrimSpace(p.Description) == "" {
		return ""
	}
	return "Role: " + p.Name + "\n" + p.Description
}

// Request builds the base agentparams.Request for this preset, including its role prompt.
func (p Preset) Request() agentparams.Request {
	return agentparams.Request{
		Model:        p.Model,
		Effort:       p.Effort,
		Mode:         p.EffectiveMode(),
		SystemPrompt: p.RolePrompt(),
		UserConfig:   p.UserConfig,
		Flags:        append([]string(nil), p.Flags...),
	}
}

func ModeLabel(mode string) string {
	if mode == "" {
		return agentparams.ModeDefault + " (default)"
	}
	return mode
}

func (p Preset) EffectiveModeLabel() string {
	effective := p.EffectiveMode()
	if p.Mode == "" {
		return effective + " (default)"
	}
	return effective
}

func boolEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func intPtrEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

type Problem struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Err  string `json:"error"`
}

var piModel = regexp.MustCompile(`^[A-Za-z0-9_-]+/[^*?:[:space:]]+$`)

func Dir(home string) string {
	return filepath.Join(home, ".sessionman", "presets")
}

func Path(home, name string) string {
	return filepath.Join(Dir(home), name, FileName)
}

// Migrate renames ~/.sessionman/profiles → presets and PROFILE.md → PRESET.md inside each entry.
// Idempotent: no-op when already migrated or nothing to migrate.
func Migrate(home string) {
	legacy := filepath.Join(home, ".sessionman", "profiles")
	target := Dir(home)
	info, err := os.Stat(legacy)
	if err != nil || !info.IsDir() {
		return
	}
	if _, err := os.Stat(target); err == nil {
		return
	}
	os.Rename(legacy, target)
	entries, err := os.ReadDir(target)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		old := filepath.Join(target, e.Name(), "PROFILE.md")
		neu := filepath.Join(target, e.Name(), FileName)
		if _, err := os.Stat(old); err == nil {
			os.Rename(old, neu)
		}
	}
}

func ValidName(name string) error {
	if !NamePattern.MatchString(name) {
		return fmt.Errorf("name must start with a letter or digit and contain only letters, digits, _ or - (at most 64 characters)")
	}
	return nil
}

func (p Preset) Validate() error {
	if err := ValidName(p.Name); err != nil {
		return err
	}
	if strings.TrimSpace(p.Description) == "" {
		return fmt.Errorf("description is empty; write when to use this preset below the front matter")
	}
	_, ok := agentparams.Agents[p.Agent]
	if !ok {
		return fmt.Errorf("unsupported agent %q; supported: %s", p.Agent, strings.Join(agentparams.AgentOrder, ", "))
	}
	if strings.TrimSpace(p.Model) == "" {
		return fmt.Errorf("model is required")
	}
	if p.Agent == "pi" && !piModel.MatchString(p.Model) {
		return fmt.Errorf("Pi requires an exact provider/model ID without a thinking suffix or wildcard")
	}
	if p.OptimalContextTokens != nil && *p.OptimalContextTokens < 0 {
		return fmt.Errorf("optimal_context_tokens must be >= 0")
	}
	return agentparams.Validate(p.Agent, agentparams.Request{Model: p.Model, Effort: p.Effort, Mode: p.Mode, UserConfig: p.UserConfig, Flags: p.Flags})
}

func AgentName(agent string) string {
	if rule, ok := agentparams.Agents[agent]; ok {
		return rule.Name
	}
	return agent
}

func EffortLabel(effort string) string {
	if effort == "" {
		return "native default"
	}
	return effort
}

func Encode(p Preset) ([]byte, error) {
	front, err := yaml.Marshal(p)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString("---\n")
	out.Write(front)
	out.WriteString("---\n\n")
	out.WriteString(strings.TrimSpace(p.Description))
	out.WriteString("\n")
	return out.Bytes(), nil
}

func Parse(name string, data []byte) (Preset, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return Preset{Name: name}, fmt.Errorf("%s must start with a --- front matter block holding agent, model and optional effort", FileName)
	}
	rest := text[len("---\n"):]
	end := strings.Index(rest, "\n---\n")
	body := ""
	if end < 0 {
		if !strings.HasSuffix(rest, "\n---") {
			return Preset{Name: name}, fmt.Errorf("%s front matter is not closed with ---", FileName)
		}
		end = len(rest) - len("\n---")
	} else {
		body = rest[end+len("\n---\n"):]
	}
	front := rest[:end]
	var fields map[string]any
	if err := yaml.Unmarshal([]byte(front), &fields); err != nil {
		return Preset{Name: name}, fmt.Errorf("%s front matter is not valid YAML: %w", FileName, err)
	}
	p := Preset{Name: name, Description: strings.TrimSpace(body)}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value, ok := fields[key].(string)
		switch key {
		case "agent", "model", "effort", "mode":
			if !ok {
				return p, fmt.Errorf("%s field %q must be a string", FileName, key)
			}
		case "user_config", "unified_config", "optimal_context_tokens", "flags":
		case "name":
			return p, fmt.Errorf("%s must not set name; the directory name is the preset name", FileName)
		case "description":
			return p, fmt.Errorf("%s must not set description in front matter; write it below the front matter", FileName)
		default:
			return p, fmt.Errorf("%s has unknown field %q; allowed: agent, model, effort, mode, user_config, unified_config, optimal_context_tokens, flags", FileName, key)
		}
		switch key {
		case "agent":
			p.Agent = value
		case "model":
			p.Model = value
		case "effort":
			p.Effort = value
		case "mode":
			p.Mode = value
		case "user_config":
			b, ok := fields[key].(bool)
			if !ok {
				return p, fmt.Errorf("%s field %q must be a boolean", FileName, key)
			}
			p.UserConfig = &b
		case "unified_config":
			b, ok := fields[key].(bool)
			if !ok {
				return p, fmt.Errorf("%s field %q must be a boolean", FileName, key)
			}
			p.UnifiedConfig = &b
		case "optimal_context_tokens":
			var v int
			switch raw := fields[key].(type) {
			case int:
				v = raw
			case int64:
				if raw > math.MaxInt || raw < math.MinInt {
					return p, fmt.Errorf("%s field %q is out of range", FileName, key)
				}
				v = int(raw)
			case uint64:
				if raw > math.MaxInt {
					return p, fmt.Errorf("%s field %q is out of range", FileName, key)
				}
				v = int(raw)
			default:
				return p, fmt.Errorf("%s field %q must be an integer", FileName, key)
			}
			if v < 0 {
				return p, fmt.Errorf("%s field %q must be >= 0", FileName, key)
			}
			p.OptimalContextTokens = &v
		case "flags":
			raw, ok := fields[key].([]any)
			if !ok {
				return p, fmt.Errorf("%s field %q must be a list of strings", FileName, key)
			}
			for _, item := range raw {
				s, ok := item.(string)
				if !ok || s == "" {
					return p, fmt.Errorf("%s field %q contains a non-string or empty entry", FileName, key)
				}
				p.Flags = append(p.Flags, s)
			}
		}
	}
	return p, p.Validate()
}

func Read(home, name string) (Preset, error) {
	if err := entryName(name); err != nil {
		return Preset{Name: name}, err
	}
	data, err := os.ReadFile(Path(home, name))
	if os.IsNotExist(err) {
		if info, statErr := os.Stat(filepath.Join(Dir(home), name)); statErr == nil && info.IsDir() {
			return Preset{Name: name}, fmt.Errorf("%s is missing", FileName)
		}
		return Preset{Name: name}, fmt.Errorf("preset %q does not exist in %s", name, Dir(home))
	}
	if err != nil {
		return Preset{Name: name}, err
	}
	return Parse(name, data)
}

// Load returns valid presets and per-entry problems so one broken entry never hides the others.
func Load(home string) ([]Preset, []Problem, error) {
	entries, err := os.ReadDir(Dir(home))
	if os.IsNotExist(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read presets directory %s: %w", Dir(home), err)
	}
	var valid []Preset
	var problems []Problem
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		path := filepath.Join(Dir(home), name)
		if !entry.IsDir() {
			problems = append(problems, Problem{Name: name, Path: path, Err: "not a preset directory; each preset is a directory containing " + FileName})
			continue
		}
		if err := ValidName(name); err != nil {
			problems = append(problems, Problem{Name: name, Path: path, Err: "directory " + err.Error()})
			continue
		}
		preset, err := Read(home, name)
		if err != nil {
			problems = append(problems, Problem{Name: name, Path: Path(home, name), Err: err.Error()})
			continue
		}
		valid = append(valid, preset)
	}
	return valid, problems, nil
}

func Create(home string, p Preset) error {
	if err := p.Validate(); err != nil {
		return err
	}
	data, err := Encode(p)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(Dir(home), 0o700); err != nil {
		return err
	}
	target := filepath.Join(Dir(home), p.Name)
	if _, err := os.Lstat(target); err == nil {
		return ErrExists
	}
	staging, err := os.MkdirTemp(Dir(home), ".staging-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	if err := os.WriteFile(filepath.Join(staging, FileName), data, 0o600); err != nil {
		return err
	}
	if _, err := os.Lstat(target); err == nil {
		return ErrExists
	}
	if err := os.Rename(staging, target); err != nil {
		if _, statErr := os.Lstat(target); statErr == nil {
			return ErrExists
		}
		return err
	}
	return nil
}

// Update replaces the preset file in place; previous valid content survives any failure.
func Update(home string, p Preset) error {
	if err := p.Validate(); err != nil {
		return err
	}
	data, err := Encode(p)
	if err != nil {
		return err
	}
	dir := filepath.Join(Dir(home), p.Name)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return fmt.Errorf("preset %q does not exist in %s", p.Name, Dir(home))
	}
	file, err := os.CreateTemp(dir, ".PRESET-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), Path(home, p.Name))
}

func Rename(home, from, to string) error {
	if err := entryName(from); err != nil {
		return err
	}
	if err := ValidName(to); err != nil {
		return err
	}
	if from == to {
		return nil
	}
	source := filepath.Join(Dir(home), from)
	if _, err := os.Stat(source); err != nil {
		return fmt.Errorf("preset %q does not exist in %s", from, Dir(home))
	}
	target := filepath.Join(Dir(home), to)
	if _, err := os.Lstat(target); err == nil && !strings.EqualFold(from, to) {
		return ErrExists
	}
	// Two-step rename lets case-only renames work on case-insensitive filesystems.
	temp := filepath.Join(Dir(home), ".rename-"+randomSuffix())
	if err := os.Rename(source, temp); err != nil {
		return err
	}
	if _, err := os.Lstat(target); err == nil {
		os.Rename(temp, source)
		return ErrExists
	}
	if err := os.Rename(temp, target); err != nil {
		os.Rename(temp, source)
		return err
	}
	return nil
}

func Delete(home, name string) error {
	if err := entryName(name); err != nil {
		return err
	}
	path := filepath.Join(Dir(home), name)
	if _, err := os.Lstat(path); err != nil {
		return fmt.Errorf("preset %q does not exist in %s", name, Dir(home))
	}
	return os.RemoveAll(path)
}

func entryName(name string) error {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") || filepath.Base(name) != name || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("invalid preset entry %q", name)
	}
	return nil
}

func Contains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

func randomSuffix() string {
	var data [8]byte
	if _, err := rand.Read(data[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(data[:])
}
