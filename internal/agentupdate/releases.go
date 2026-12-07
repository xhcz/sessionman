package agentupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	platform "runtime"
	"strings"

	"github.com/xhcz/sessionman/internal/runtime"
)

const piPackage = "@earendil-works/pi-coding-agent"

func (s Service) latest(ctx context.Context, agent string) (Release, error) {
	switch agent {
	case "pi":
		return s.latestNPM(ctx, piPackage)
	case "claude":
		return s.latestClaude(ctx)
	case "codex":
		return s.latestCodex(ctx)
	case "agy":
		return s.latestAGY(ctx)
	default:
		return Release{}, fmt.Errorf("unsupported agent %q", agent)
	}
}

func (s Service) latestNPM(ctx context.Context, pkg string) (Release, error) {
	data, err := s.fetch(ctx, "https://registry.npmjs.org/"+pkg+"/latest", 4<<20, true)
	if err != nil {
		return Release{}, err
	}
	var release Release
	if err := json.Unmarshal(data, &release); err != nil {
		return Release{}, err
	}
	return release, nil
}

func (s Service) latestClaude(ctx context.Context) (Release, error) {
	const base = "https://downloads.claude.ai/claude-code-releases"
	rawVersion, err := s.fetch(ctx, base+"/latest", 1<<10, true)
	if err != nil {
		return Release{}, err
	}
	version := strings.TrimSpace(string(rawVersion))
	if version == "" {
		return Release{}, fmt.Errorf("empty Claude Code latest version")
	}
	manifestData, err := s.fetch(ctx, base+"/"+version+"/manifest.json", 1<<20, true)
	if err != nil {
		return Release{}, err
	}
	var manifest struct {
		Platforms map[string]struct {
			Binary   string `json:"binary"`
			Checksum string `json:"checksum"`
		} `json:"platforms"`
	}
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return Release{}, err
	}
	platformKey, err := claudePlatformKey()
	if err != nil {
		return Release{}, err
	}
	entry, ok := manifest.Platforms[platformKey]
	if !ok || entry.Binary == "" {
		return Release{}, fmt.Errorf("Claude Code release %s missing platform %s", version, platformKey)
	}
	if checksum, err := hex.DecodeString(entry.Checksum); err != nil || len(checksum) != sha256.Size {
		return Release{}, fmt.Errorf("invalid Claude Code release SHA256")
	}
	return Release{
		Version: version,
		URL:     base + "/" + version + "/" + platformKey + "/" + entry.Binary,
		SHA256:  entry.Checksum,
	}, nil
}

func (s Service) latestCodex(ctx context.Context) (Release, error) {
	release, err := s.latestNPM(ctx, "@openai/codex")
	if err != nil {
		return Release{}, err
	}
	assetURL, err := codexReleaseURL(release.Version)
	if err != nil {
		return Release{}, err
	}
	release.URL = assetURL
	return release, nil
}

func (s Service) latestAGY(ctx context.Context) (Release, error) {
	platformID := platform.GOOS + "_" + platform.GOARCH
	if platform.GOOS == "linux" && isMusl() {
		platformID += "_musl"
	}
	data, err := s.fetch(ctx, "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/"+platformID+".json", 1<<20, true)
	if err != nil {
		return Release{}, err
	}
	var release Release
	if err := json.Unmarshal(data, &release); err != nil {
		return Release{}, err
	}
	parsed, err := url.Parse(release.URL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return Release{}, fmt.Errorf("invalid AGY release URL")
	}
	if checksum, err := hex.DecodeString(release.SHA512); err != nil || len(checksum) != sha512.Size {
		return Release{}, fmt.Errorf("invalid AGY release SHA512")
	}
	return release, nil
}

func (s Service) fetch(ctx context.Context, endpoint string, limit int64, text bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "SessionMan-agent-updater")
	response, err := s.HTTPClient.Do(req)
	if err != nil {
		s.logHTTP(endpoint, nil, 0, text, err)
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = fmt.Errorf("release response exceeds size limit")
	}
	if err == nil && response.StatusCode != http.StatusOK {
		err = fmt.Errorf("release request returned HTTP %d", response.StatusCode)
	}
	s.logHTTP(endpoint, data, response.StatusCode, text, err)
	return data, err
}

func (s Service) stage(ctx context.Context, agent string, release Release, dir string) (string, error) {
	switch agent {
	case "pi":
		return s.stagePi(ctx, release, dir)
	case "claude":
		return s.stageClaude(ctx, release, dir)
	case "codex":
		return s.stageCodex(ctx, release, dir)
	case "agy":
		return s.stageAGY(ctx, release, dir)
	default:
		return "", fmt.Errorf("unsupported agent %q", agent)
	}
}

func (s Service) stagePi(ctx context.Context, release Release, dir string) (string, error) {
	npmExe := resolveNPMExecutable()
	plan := runtime.CommandPlan{
		Executable: npmExe,
		Args:       []string{"install", "--global", "--prefix", dir, "--registry=https://registry.npmjs.org", "--engine-strict", "--no-audit", "--no-fund", piPackage + "@" + release.Version},
		Env:        map[string]string{"NPM_CONFIG_UPDATE_NOTIFIER": "false"},
	}
	if npmDir := filepath.Dir(npmExe); npmDir != "." && npmDir != "" {
		plan.Env["PATH"] = npmDir + string(os.PathListSeparator) + os.Getenv("PATH")
	}
	result, err := s.Runner.Execute(ctx, plan, runtime.ExecuteOptions{CancelProcessGroup: true})
	if err != nil {
		return "", fmt.Errorf("install pi: %w: %s", err, runtime.RedactSecrets(result.Stderr))
	}
	if platform.GOOS == "windows" {
		return filepath.Join(dir, "pi.cmd"), nil
	}
	return filepath.Join(dir, "bin", "pi"), nil
}

func (s Service) stageClaude(ctx context.Context, release Release, dir string) (string, error) {
	data, err := s.fetch(ctx, release.URL, 1<<30, false)
	if err != nil {
		return "", err
	}
	checksum := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(checksum[:]), release.SHA256) {
		return "", fmt.Errorf("Claude Code release SHA256 mismatch")
	}
	return writeStagedBinary(dir, "claude", data)
}

func (s Service) stageCodex(ctx context.Context, release Release, dir string) (string, error) {
	data, err := s.fetch(ctx, release.URL, 256<<20, false)
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(strings.SplitN(release.URL, "?", 2)[0], ".tar.gz") {
		extracted, err := extractTarGzBinary(data, func(name string) bool {
			base := filepath.Base(name)
			return strings.HasPrefix(base, "codex-") && !strings.HasSuffix(base, ".sigstore")
		})
		if err != nil {
			return "", fmt.Errorf("extract codex archive: %w", err)
		}
		data = extracted
	}
	return writeStagedBinary(dir, "codex", data)
}

func (s Service) stageAGY(ctx context.Context, release Release, dir string) (string, error) {
	data, err := s.fetch(ctx, release.URL, 256<<20, false)
	if err != nil {
		return "", err
	}
	checksum := sha512.Sum512(data)
	if !strings.EqualFold(hex.EncodeToString(checksum[:]), release.SHA512) {
		return "", fmt.Errorf("AGY release SHA512 mismatch")
	}
	if strings.HasSuffix(strings.SplitN(release.URL, "?", 2)[0], ".tar.gz") {
		extracted, err := extractTarGzBinary(data, func(name string) bool {
			return name == "antigravity" || name == "./antigravity"
		})
		if err != nil {
			return "", fmt.Errorf("AGY archive has no antigravity executable: %w", err)
		}
		data = extracted
	}
	return writeStagedBinary(dir, "agy", data)
}

func writeStagedBinary(dir, agent string, data []byte) (string, error) {
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		return "", err
	}
	name := agent
	if platform.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(bin, name)
	return path, os.WriteFile(path, data, 0755)
}

func extractTarGzBinary(data []byte, match func(string) bool) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tarReader := tar.NewReader(gz)
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if !match(header.Name) {
			continue
		}
		if header.Typeflag != tar.TypeReg || header.Size > 256<<20 {
			return nil, fmt.Errorf("invalid archive executable %s", header.Name)
		}
		return io.ReadAll(io.LimitReader(tarReader, (256<<20)+1))
	}
	return nil, fmt.Errorf("executable not found in archive")
}

func isMusl() bool {
	matches, _ := filepath.Glob("/lib/ld-musl-*.so.1")
	return len(matches) > 0
}

func claudePlatformKey() (string, error) {
	arch := "x64"
	if platform.GOARCH == "arm64" {
		arch = "arm64"
	} else if platform.GOARCH != "amd64" {
		return "", fmt.Errorf("unsupported architecture %s", platform.GOARCH)
	}
	switch platform.GOOS {
	case "darwin":
		return "darwin-" + arch, nil
	case "linux":
		if isMusl() {
			return "linux-" + arch + "-musl", nil
		}
		return "linux-" + arch, nil
	case "windows":
		return "win32-" + arch, nil
	default:
		return "", fmt.Errorf("unsupported OS %s", platform.GOOS)
	}
}

func codexReleaseURL(version string) (string, error) {
	var arch string
	switch platform.GOARCH {
	case "arm64":
		arch = "aarch64"
	case "amd64":
		arch = "x86_64"
	default:
		return "", fmt.Errorf("unsupported architecture %s", platform.GOARCH)
	}
	var asset string
	switch platform.GOOS {
	case "darwin":
		asset = fmt.Sprintf("codex-%s-apple-darwin.tar.gz", arch)
	case "linux":
		asset = fmt.Sprintf("codex-%s-unknown-linux-musl.tar.gz", arch)
	case "windows":
		asset = fmt.Sprintf("codex-%s-pc-windows-msvc.exe", arch)
	default:
		return "", fmt.Errorf("unsupported OS %s", platform.GOOS)
	}
	return fmt.Sprintf("https://github.com/openai/codex/releases/download/rust-v%s/%s", version, asset), nil
}

func resolveNPMExecutable() string {
	if path, err := exec.LookPath("npm"); err == nil {
		return path
	}
	if platform.GOOS == "windows" {
		if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
			candidate := filepath.Join(localAppData, "sessionman", "node", "npm.cmd")
			if _, err := os.Stat(candidate); err == nil {
				return candidate
			}
		}
		return "npm"
	}
	dataHome := os.Getenv("XDG_DATA_HOME")
	if dataHome == "" {
		home := os.Getenv("HOME")
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home != "" {
			dataHome = filepath.Join(home, ".local", "share")
		}
	}
	if dataHome != "" {
		candidate := filepath.Join(dataHome, "sessionman", "node", "bin", "npm")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "npm"
}

func (s Service) probeLog(path, output string, err error) {
	if !s.Debug {
		return
	}
	entry := map[string]any{"event": "external_call", "input": map[string]any{"executable": path, "args": []string{"--version"}}, "output": runtime.RedactSecrets(output)}
	if err != nil {
		entry["error"] = runtime.RedactSecrets(err.Error())
	}
	data, _ := json.Marshal(entry)
	fmt.Fprintln(s.Log, string(data))
}

func (s Service) logHTTP(endpoint string, data []byte, status int, isText bool, err error) {
	if !s.Debug {
		return
	}
	entry := map[string]any{"event": "agent_release_http", "input": endpoint, "status": status}
	if isText {
		entry["output"] = runtime.RedactSecrets(string(data))
	} else {
		sum := sha512.Sum512(data)
		entry["output"] = map[string]any{"bytes": len(data), "sha512": hex.EncodeToString(sum[:])}
	}
	if err != nil {
		entry["error"] = runtime.RedactSecrets(err.Error())
	}
	encoded, _ := json.Marshal(entry)
	fmt.Fprintln(s.Log, string(encoded))
}
