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

	"github.com/xhcz/sessionman/internal/clibin"
	"github.com/xhcz/sessionman/internal/runtime"
)

func (s Service) latest(ctx context.Context, agent string) (Release, error) {
	switch agent {
	case "pi":
		return s.piRelease(ctx, "")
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

func assetSHA256(name, digest string) (string, error) {
	value, ok := strings.CutPrefix(digest, "sha256:")
	checksum, err := hex.DecodeString(value)
	if !ok || err != nil || len(checksum) != sha256.Size {
		return "", fmt.Errorf("invalid digest for %s", name)
	}
	return value, nil
}

func (s Service) latestCodex(ctx context.Context) (Release, error) {
	var info struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name, Digest string
		} `json:"assets"`
	}
	data, err := s.fetch(ctx, "https://api.github.com/repos/openai/codex/releases/latest", 2<<20, false)
	if err != nil {
		return Release{}, err
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return Release{}, err
	}
	version := strings.TrimPrefix(info.Tag, "rust-v")
	if _, err := clibin.StableVersion(version); err != nil {
		return Release{}, err
	}
	asset, err := codexReleaseURL(version)
	if err != nil {
		return Release{}, err
	}
	release := Release{Version: version, URL: asset}
	if platform.GOOS == "windows" {
		for _, a := range info.Assets {
			if a.Name == filepath.Base(asset) {
				release.SHA256, err = assetSHA256(a.Name, a.Digest)
				return release, err
			}
		}
		return Release{}, fmt.Errorf("missing Codex Windows package or SHA256 for %s", version)
	}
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
	if platform.GOOS == "windows" {
		if !strings.EqualFold(fmt.Sprintf("%x", sha256.Sum256(data)), release.SHA256) {
			return "", fmt.Errorf("Codex package SHA256 mismatch")
		}
		// Keep the package layout. The Windows sandbox and execution helpers
		// are sibling resources of the native CLI.
		cmd := exec.CommandContext(ctx, "tar.exe", "-xzf", "-", "-C", dir)
		cmd.Stdin = bytes.NewReader(data)
		clibin.Background(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("unpack Codex: %w: %s", err, out)
		}
		return filepath.Join(dir, "bin", "codex.exe"), nil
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
	// The Windows executable exceeds 256 MiB before staging.
	data, err := s.fetch(ctx, release.URL, 512<<20, false)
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
		asset = fmt.Sprintf("codex-package-%s-pc-windows-msvc.tar.gz", arch)
	default:
		return "", fmt.Errorf("unsupported OS %s", platform.GOOS)
	}
	return fmt.Sprintf("https://github.com/openai/codex/releases/download/rust-v%s/%s", version, asset), nil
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
