package drivers

import (
	"fmt"
	"regexp"
	goruntime "runtime"
	"strings"

	"github.com/xhcz/sessionman/internal/clibin"
	"github.com/xhcz/sessionman/internal/runtime"
)

var (
	claudeVersionPattern = regexp.MustCompile(`^(stable|latest|[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9._-]+)?)$`)
	codexVersionPattern  = regexp.MustCompile(`^(latest|stable|(rust-)?v?[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9._-]+)?)$`)
)

// ClaudeInstaller installs Claude Code using Anthropic's official native installer.
type ClaudeInstaller struct{}

func (ClaudeInstaller) PlanInstall(version string) (runtime.CommandPlan, error) {
	return claudeInstallPlan(version, goruntime.GOOS)
}

func claudeInstallPlan(version, platform string) (runtime.CommandPlan, error) {
	if version != "" && !claudeVersionPattern.MatchString(version) {
		return runtime.CommandPlan{}, fmt.Errorf("invalid Claude Code version %q: expected semver, \"stable\", or \"latest\"", version)
	}
	if platform == "windows" {
		script := `$ErrorActionPreference = 'Stop'; Invoke-RestMethod -Uri 'https://claude.ai/install.ps1' | Invoke-Expression`
		if version != "" {
			script = fmt.Sprintf(`$ErrorActionPreference = 'Stop'; & ([scriptblock]::Create((Invoke-RestMethod -Uri 'https://claude.ai/install.ps1'))) '%s'`, version)
		}
		return runtime.CommandPlan{
			Executable: "powershell",
			Args:       []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", script},
		}, nil
	}
	if version != "" {
		script := `set -euo pipefail
installer=$(mktemp)
trap 'rm -f "$installer"' EXIT
curl --fail --silent --show-error --location https://claude.ai/install.sh --output "$installer"
bash "$installer" "$1"`
		return runtime.CommandPlan{
			Executable: "bash",
			Args:       []string{"-c", script, "_", version},
		}, nil
	}
	script := `set -euo pipefail
installer=$(mktemp)
trap 'rm -f "$installer"' EXIT
curl --fail --silent --show-error --location https://claude.ai/install.sh --output "$installer"
bash "$installer"`
	return runtime.CommandPlan{
		Executable: "bash",
		Args:       []string{"-c", script},
	}, nil
}

// CodexInstaller installs Codex CLI using OpenAI's official native installer.
type CodexInstaller struct{}

func (CodexInstaller) PlanInstall(version string) (runtime.CommandPlan, error) {
	return codexInstallPlan(version, goruntime.GOOS)
}

func codexInstallPlan(version, platform string) (runtime.CommandPlan, error) {
	if version != "" && !codexVersionPattern.MatchString(version) {
		return runtime.CommandPlan{}, fmt.Errorf("invalid Codex CLI version %q", version)
	}
	env := map[string]string{
		"CODEX_NON_INTERACTIVE": "1",
	}
	if version != "" {
		env["CODEX_RELEASE"] = version
	}
	if platform == "windows" {
		script := `$ErrorActionPreference = 'Stop'; Invoke-RestMethod -Uri 'https://chatgpt.com/codex/install.ps1' | Invoke-Expression`
		return runtime.CommandPlan{
			Executable: "powershell",
			Args:       []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", script},
			Env:        env,
		}, nil
	}
	script := `set -eu
installer=$(mktemp)
trap 'rm -f "$installer"' EXIT
curl --fail --silent --show-error --location https://chatgpt.com/codex/install.sh --output "$installer"
sh "$installer"`
	return runtime.CommandPlan{
		Executable: "sh",
		Args:       []string{"-c", script},
		Env:        env,
	}, nil
}

// Pi ships a standalone executable with its runtime and resource files.
type PiInstaller struct{}

func (PiInstaller) PlanInstall(version string) (runtime.CommandPlan, error) {
	args := []string{"agent", "install", "pi"}
	if version != "" {
		if version != "stable" && version != "latest" {
			v, err := clibin.StableVersion(version)
			if err != nil || v != strings.TrimPrefix(version, "v") {
				return runtime.CommandPlan{}, fmt.Errorf("invalid stable Pi version %q", version)
			}
		}
		args = append(args, "--version", version)
	}
	return runtime.CommandPlan{Executable: "sm", Args: args}, nil
}
