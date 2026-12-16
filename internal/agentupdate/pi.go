package agentupdate

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/xhcz/sessionman/internal/clibin"
)

func piAssetName() (string, error) {
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	if arch == "" {
		return "", fmt.Errorf("no Pi standalone release for %s", runtime.GOARCH)
	}
	extension := ".tar.gz"
	switch runtime.GOOS {
	case "darwin", "linux":
	case "windows":
		extension = ".zip"
	default:
		return "", fmt.Errorf("no Pi standalone release for %s", runtime.GOOS)
	}
	return "pi-" + runtime.GOOS + "-" + arch + extension, nil
}

func (s Service) piRelease(ctx context.Context, version string) (Release, error) {
	version = strings.TrimPrefix(version, "v")
	asset, err := piAssetName()
	if err != nil {
		return Release{}, err
	}
	tag := "latest"
	if version != "" && version != "latest" && version != "stable" {
		v, err := clibin.StableVersion(version)
		if err != nil || v != version {
			return Release{}, fmt.Errorf("invalid stable Pi version %q", version)
		}
		tag = "tags/v" + v
	}
	data, err := s.fetch(ctx, "https://api.github.com/repos/earendil-works/pi/releases/"+tag, 2<<20, false)
	if err != nil {
		return Release{}, err
	}
	var info struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name, Digest string
			URL          string `json:"browser_download_url"`
		}
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return Release{}, err
	}
	v := strings.TrimPrefix(info.Tag, "v")
	if stable, err := clibin.StableVersion(v); err != nil || stable != v || (tag != "latest" && v != version) {
		return Release{}, fmt.Errorf("unexpected Pi release %q", info.Tag)
	}
	for _, a := range info.Assets {
		if a.Name != asset {
			continue
		}
		digest, err := assetSHA256(a.Name, a.Digest)
		if err != nil {
			return Release{}, err
		}
		return Release{Version: v, URL: a.URL, SHA256: digest}, nil
	}
	return Release{}, fmt.Errorf("Pi %s does not publish %s", v, asset)
}

func (s Service) stagePi(ctx context.Context, release Release, dir string) (string, error) {
	data, err := s.fetch(ctx, release.URL, 160<<20, false)
	if err != nil {
		return "", err
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != release.SHA256 {
		return "", fmt.Errorf("Pi archive checksum mismatch")
	}
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return "", err
		}
		if err := os.CopyFS(bin, archive); err != nil {
			return "", err
		}
		return filepath.Join(bin, "pi.exe"), nil
	}
	// Keep the verified release's sibling resources with the executable (WASM,
	// native modules, templates and docs). tar is part of the supported Unix OSes.
	cmd := exec.CommandContext(ctx, "tar", "-xzf", "-", "--strip-components=1", "-C", bin)
	cmd.Stdin = bytes.NewReader(data)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("unpack Pi: %w: %s", err, out)
	}
	return filepath.Join(bin, "pi"), nil
}

func (s Service) InstallPi(ctx context.Context, version string) (clibin.Candidate, error) {
	s = s.defaults()
	if s.InstallRoot == "" {
		s.InstallRoot = clibin.UserInstallRoot()
	}
	if err := os.MkdirAll(s.InstallRoot, 0700); err != nil {
		return clibin.Candidate{}, err
	}
	var report Report
	err := withLock(filepath.Join(s.InstallRoot, ".pi.lock"), func() error {
		release, err := s.piRelease(ctx, version)
		if err != nil {
			return err
		}
		active := filepath.Join(clibin.ActiveDir(s.InstallRoot, "pi"), clibin.ManagedExecutables("pi")[0])
		if file, err := os.Lstat(active); err == nil && file.Mode().IsRegular() {
			if version, err := s.Probe(ctx, active); err == nil && version == release.Version {
				report.Path, report.CurrentVersion = active, version
				return nil
			}
		}
		return s.deploy(ctx, "pi", release, &report, true)
	})
	return clibin.Candidate{Path: report.Path, Version: report.CurrentVersion}, err
}
