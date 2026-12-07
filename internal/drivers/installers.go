package drivers

import (
	"fmt"
	"regexp"
	goruntime "runtime"
	"strings"

	"github.com/xhcz/sessionman/internal/runtime"
)

var (
	claudeVersionPattern = regexp.MustCompile(`^(stable|latest|[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9._-]+)?)$`)
	codexVersionPattern  = regexp.MustCompile(`^(latest|stable|(rust-)?v?[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9._-]+)?)$`)
	npmVersionPattern    = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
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

// PiInstaller installs Pi Coding Agent via npm, bootstrapping Node.js LTS on demand when npm is missing.
type PiInstaller struct {
	Package string
}

func (d PiInstaller) PlanInstall(version string) (runtime.CommandPlan, error) {
	return piInstallPlan(d.Package, version, goruntime.GOOS)
}

func piInstallPlan(pkg, version, platform string) (runtime.CommandPlan, error) {
	spec := pkg
	if version != "" {
		if strings.ContainsAny(version, " \t\r\n") || !npmVersionPattern.MatchString(version) {
			return runtime.CommandPlan{}, fmt.Errorf("invalid version %q", version)
		}
		spec += "@" + version
	}
	if platform == "windows" {
		script := fmt.Sprintf(`$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$spec = '%s'
$npmCmd = Get-Command npm -ErrorAction SilentlyContinue
if ($npmCmd) {
    & $npmCmd.Source install --global $spec
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    exit 0
}
$nodeDir = Join-Path $env:LOCALAPPDATA 'sessionman\node'
$managedNpm = Join-Path $nodeDir 'npm.cmd'
if (-not (Test-Path -LiteralPath $managedNpm -PathType Leaf)) {
    $arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'x64' }
    $baseUrl = 'https://nodejs.org/dist/latest-v22.x'
    $sums = Invoke-RestMethod -Uri "$baseUrl/SHASUMS256.txt"
    $line = ($sums -split "`+"`n"+`") | Where-Object { $_ -match "node-v[\d.]+-win-$arch\.zip$" } | Select-Object -First 1
    if (-not $line) { throw "Could not find Node.js LTS Windows $arch archive in SHASUMS256.txt" }
    $parts = ($line.Trim() -split '\s+')
    $expectedHash = $parts[0]
    $archiveName = $parts[1]
    $tmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("sm-node-" + [System.Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Force -Path $tmpDir | Out-Null
    try {
        $zipPath = Join-Path $tmpDir $archiveName
        Invoke-WebRequest -UseBasicParsing -Uri "$baseUrl/$archiveName" -OutFile $zipPath
        $actualHash = (Get-FileHash -Algorithm SHA256 -LiteralPath $zipPath).Hash
        if ($actualHash -ine $expectedHash) {
            throw "Node.js archive SHA256 mismatch: expected $expectedHash, got $actualHash"
        }
        $extractDir = Join-Path $tmpDir 'extract'
        Expand-Archive -LiteralPath $zipPath -DestinationPath $extractDir -Force
        $inner = Get-ChildItem -LiteralPath $extractDir -Directory | Select-Object -First 1
        if (-not $inner) { throw "Extracted Node.js archive is empty" }
        $parent = Split-Path -Parent $nodeDir
        New-Item -ItemType Directory -Force -Path $parent | Out-Null
        if (Test-Path -LiteralPath $nodeDir) { Remove-Item -LiteralPath $nodeDir -Recurse -Force }
        Move-Item -LiteralPath $inner.FullName -Destination $nodeDir
    } finally {
        Remove-Item -LiteralPath $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
$env:PATH = "$nodeDir;$env:PATH"
$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$pathEntries = if ($userPath) { $userPath -split ';' | Where-Object { $_ -ne '' } } else { @() }
if (-not ($pathEntries | Where-Object { $_.TrimEnd('\') -ieq $nodeDir.TrimEnd('\') })) {
    $newUserPath = if ($userPath) { "$userPath;$nodeDir" } else { $nodeDir }
    [Environment]::SetEnvironmentVariable('Path', $newUserPath, 'User')
}
& $managedNpm install --global --prefix $nodeDir $spec
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }`, spec)
		return runtime.CommandPlan{
			Executable: "powershell",
			Args:       []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", script},
		}, nil
	}

	script := fmt.Sprintf(`set -eu
spec='%s'
if command -v npm >/dev/null 2>&1; then
  npm install --global "$spec"
  exit 0
fi
node_dir="${XDG_DATA_HOME:-$HOME/.local/share}/sessionman/node"
bin_dir="$HOME/.local/bin"
if [ ! -x "$node_dir/bin/npm" ]; then
  case "$(uname -s)" in
    Darwin) node_os="darwin" ;;
    Linux)  node_os="linux" ;;
    *) echo "Unsupported OS for on-demand Node.js install: $(uname -s)" >&2; exit 1 ;;
  esac
  case "$(uname -m)" in
    arm64|aarch64) node_arch="arm64" ;;
    x86_64|amd64)  node_arch="x64" ;;
    *) echo "Unsupported architecture for on-demand Node.js install: $(uname -m)" >&2; exit 1 ;;
  esac
  base_url="https://nodejs.org/dist/latest-v22.x"
  sums=$(curl --fail --silent --show-error --location "$base_url/SHASUMS256.txt")
  line=$(printf '%%s\n' "$sums" | grep -E "node-v[0-9.]+-${node_os}-${node_arch}\.tar\.gz$" | head -n 1 || true)
  if [ -z "$line" ]; then
    echo "Could not find Node.js LTS archive for ${node_os}-${node_arch}" >&2
    exit 1
  fi
  expected_hash=$(printf '%%s\n' "$line" | awk '{print $1}')
  archive_name=$(printf '%%s\n' "$line" | awk '{print $2}')
  tmpdir=$(mktemp -d)
  trap 'rm -rf "$tmpdir"' EXIT
  curl --fail --silent --show-error --location "$base_url/$archive_name" --output "$tmpdir/$archive_name"
  if command -v sha256sum >/dev/null 2>&1; then
    actual_hash=$(sha256sum "$tmpdir/$archive_name" | awk '{print $1}')
  elif command -v shasum >/dev/null 2>&1; then
    actual_hash=$(shasum -a 256 "$tmpdir/$archive_name" | awk '{print $1}')
  else
    echo "Neither sha256sum nor shasum is available to verify Node.js download" >&2
    exit 1
  fi
  if [ "$actual_hash" != "$expected_hash" ]; then
    echo "Node.js archive SHA256 mismatch: expected $expected_hash, got $actual_hash" >&2
    exit 1
  fi
  mkdir -p "$tmpdir/extract" "$(dirname "$node_dir")"
  tar -xzf "$tmpdir/$archive_name" -C "$tmpdir/extract" --strip-components=1
  rm -rf "$node_dir"
  mv "$tmpdir/extract" "$node_dir"
fi
mkdir -p "$bin_dir"
ln -sf "$node_dir/bin/node" "$bin_dir/node"
PATH="$node_dir/bin:$PATH"
export PATH
npm install --global --prefix "$HOME/.local" "$spec"`, spec)
	return runtime.CommandPlan{
		Executable: "sh",
		Args:       []string{"-c", script},
	}, nil
}
