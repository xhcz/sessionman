package drivers

import (
	"context"
	"fmt"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/runtime"
)

func agyAgent() runtime.Agent {
	return runtime.Agent{
		ID: "agy", Name: "Antigravity CLI", Binary: "agy",
		Launch: NativeLaunch{Binary: "agy"},
		Models: AGYModels{},
		Usage:  AGYUsage{},
		Auth: AGYAuth{NativeAuth: NativeAuth{
			Command:           runtime.CommandPlan{Executable: "agy", Args: []string{"login"}, Agent: "agy"},
			Instruction:       "Sign in using Antigravity CLI's native login. Authentication is shared through the OS keyring.",
			LogoutCommand:     runtime.CommandPlan{Executable: "agy", Args: []string{"logout"}, Agent: "agy"},
			LogoutInstruction: "Sign out of the shared native Antigravity account.",
		}},
		Install:      AGYInstaller{},
		Capabilities: []runtime.Capability{runtime.CapabilityLaunch, runtime.CapabilityAuthLogin, runtime.CapabilityAuthLogout, runtime.CapabilityAuthStatus, runtime.CapabilityModelList, runtime.CapabilityModelSelect, runtime.CapabilityUsage, runtime.CapabilityExec},
	}
}

type AGYAuth struct {
	NativeAuth
}

func (AGYAuth) SupportsStatus() bool { return true }

func (AGYAuth) Status(ctx context.Context, runner runtime.Runner) (runtime.AuthStatus, error) {
	result, err := runner.Execute(ctx, runtime.CommandPlan{Executable: "agy", Args: []string{"login", "--status"}, Agent: "agy"}, runtime.ExecuteOptions{SkipNativeDirs: true})
	output := strings.TrimSpace(stripANSI(result.Stdout + "\n" + result.Stderr))
	lower := strings.ToLower(output)
	if err == nil && strings.HasPrefix(lower, "signed in as ") {
		return runtime.AuthStatus{Supported: true, Providers: []runtime.AuthProvider{{ID: "agy"}}}, nil
	}
	if strings.Contains(lower, "keychain is locked") {
		return runtime.AuthStatus{}, fmt.Errorf("read agy authentication status: %s", output)
	}
	if isAGYStatusFlagUnsupported(lower) {
		return agyAuthStatusFromModels(ctx, runner)
	}
	if isAGYUnauthenticatedOutput(lower) {
		return runtime.AuthStatus{Supported: true, Providers: []runtime.AuthProvider{}}, nil
	}
	if err == nil {
		err = fmt.Errorf("unrecognized output %q", output)
	}
	return runtime.AuthStatus{}, statusParseError("agy", probeFailure(result, err), nil)
}

func isAGYStatusFlagUnsupported(lower string) bool {
	return strings.Contains(lower, "flag provided but not defined") ||
		strings.Contains(lower, "unknown flag") ||
		strings.Contains(lower, "unknown command")
}

func isAGYUnauthenticatedOutput(lower string) bool {
	return strings.Contains(lower, "not signed in") ||
		strings.Contains(lower, "not logged in") ||
		strings.Contains(lower, "unauthenticated") ||
		strings.Contains(lower, "no credentials") ||
		strings.Contains(lower, "please log in") ||
		strings.Contains(lower, "please sign in")
}

func agyAuthStatusFromModels(ctx context.Context, runner runtime.Runner) (runtime.AuthStatus, error) {
	result, err := runner.Execute(ctx, runtime.CommandPlan{Executable: "agy", Args: []string{"models"}, Agent: "agy"}, runtime.ExecuteOptions{SkipNativeDirs: true})
	if err != nil {
		output := strings.ToLower(strings.TrimSpace(stripANSI(result.Stdout + "\n" + result.Stderr)))
		if isAGYUnauthenticatedOutput(output) {
			return runtime.AuthStatus{Supported: true, Providers: []runtime.AuthProvider{}}, nil
		}
		return runtime.AuthStatus{}, fmt.Errorf("read Antigravity account models: %w", probeFailure(result, err))
	}
	models, err := parseAGYModels(result.Stdout, "")
	if err != nil {
		return runtime.AuthStatus{}, err
	}
	if len(models) == 0 {
		return runtime.AuthStatus{}, fmt.Errorf("agy models returned an empty catalog without account status")
	}
	return runtime.AuthStatus{
		Supported: true,
		Providers: authProviders(true, runtime.AuthProvider{ID: "agy"}),
	}, nil
}

type AGYModels struct{}

func (AGYModels) ListModels(ctx context.Context, runner runtime.Runner) ([]runtime.Model, error) {
	result, err := runner.Execute(ctx, runtime.CommandPlan{Executable: "agy", Args: []string{"models"}, Agent: "agy"}, runtime.ExecuteOptions{SkipNativeDirs: true})
	if err != nil {
		return nil, fmt.Errorf("read Antigravity account models: %w", probeFailure(result, err))
	}
	var settings struct {
		Model string `json:"model"`
	}
	readSettings(filepath.Join(nativedirs.AgyAppDataDir(""), "settings.json"), &settings)
	return parseAGYModels(result.Stdout, settings.Model)
}

// parseAGYModels folds agy's one-id-per-effort listing (gemini-4-neon-high
// "Gemini 4 Neon (High)") into one model per base id, the id agy's --model and
// ACP model option take alongside a separate effort. selected is the display
// name agy's settings.json records as the current model.
func parseAGYModels(output, selected string) ([]runtime.Model, error) {
	order := agentparams.Agents["agy"].Efforts
	models := make([]runtime.Model, 0)
	index := make(map[string]int)
	seen := make(map[string]bool)
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(stripANSI(line))
		if line == "" || line == "Fetching available models..." {
			continue
		}
		id, name, ok := strings.Cut(line, "\t")
		name = strings.TrimSpace(name)
		if !ok || id == "" || strings.ContainsAny(id, " \t\r") || name == "" {
			return nil, fmt.Errorf("parse Antigravity models: expected tab-separated model ID and display name, got %q", line)
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		base, baseName, effort := id, name, ""
		for _, candidate := range order {
			trimmedID, idOK := strings.CutSuffix(id, "-"+candidate)
			suffix := " (" + candidate + ")"
			if idOK && trimmedID != "" && len(name) > len(suffix) && strings.EqualFold(name[len(name)-len(suffix):], suffix) {
				base, baseName, effort = trimmedID, name[:len(name)-len(suffix)], candidate
				break
			}
		}
		at, exists := index[base]
		if !exists {
			at = len(models)
			index[base] = at
			models = append(models, runtime.Model{ID: base, DisplayName: baseName, Source: "agy models"})
		}
		if effort != "" && !slices.Contains(models[at].Efforts, effort) {
			models[at].Efforts = append(models[at].Efforts, effort)
		}
		if selected != "" && name == selected {
			models[at].Recommended = true
		}
	}
	for i := range models {
		slices.SortFunc(models[i].Efforts, func(a, b string) int {
			return slices.Index(order, a) - slices.Index(order, b)
		})
	}
	return models, nil
}

type AGYInstaller struct{}

func (AGYInstaller) PlanInstall(version string) (runtime.CommandPlan, error) {
	return agyInstallPlan(version, goruntime.GOOS)
}

func agyInstallPlan(version, platform string) (runtime.CommandPlan, error) {
	if version != "" {
		return runtime.CommandPlan{}, fmt.Errorf("Antigravity's official installer does not support selecting a version")
	}
	if platform == "windows" {
		script := `$ErrorActionPreference = 'Stop'; Invoke-RestMethod -Uri 'https://antigravity.google/cli/install.ps1' | Invoke-Expression`
		return runtime.CommandPlan{Executable: "powershell", Args: []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", script}}, nil
	}
	script := `set -euo pipefail
installer=$(mktemp)
trap 'rm -f "$installer"' EXIT
curl --fail --silent --show-error --location https://antigravity.google/cli/install.sh --output "$installer"
bash "$installer"`
	return runtime.CommandPlan{Executable: "bash", Args: []string{"-c", script}}, nil
}
