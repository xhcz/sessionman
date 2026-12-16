package clibin

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

type Candidate struct {
	Warning string `json:"warning,omitempty" yaml:"warning,omitempty"`
	Path    string `json:"path" yaml:"path"`
	Version string `json:"version" yaml:"version"`
}
type ProbeLog func(path, output string, err error)

const DiscoveryTimeout = 3 * time.Second

var selections = struct {
	sync.Mutex
	items map[string]Candidate
}{items: map[string]Candidate{}}
var logMutex sync.Mutex

func Probe(ctx context.Context, path string, timeout time.Duration, log ProbeLog) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	Background(cmd)
	cmd.Env = NodeEnvironment(path, os.Environ())
	cmd.WaitDelay = 250 * time.Millisecond
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	err := cmd.Run()
	raw := strings.TrimSpace(out.String())
	diagnostic := strings.TrimSpace(stderr.String())
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		err = fmt.Errorf("%s --version: %w", path, err)
		if diagnostic != "" {
			err = fmt.Errorf("%w: %s", err, diagnostic)
		}
	} else {
		if raw == "" {
			raw = diagnostic
		}
		if raw == "" {
			err = fmt.Errorf("%s --version returned no version", path)
		}
	}
	if log != nil {
		logMutex.Lock()
		log(path, out.String()+stderr.String(), err)
		logMutex.Unlock()
	}
	if err != nil {
		return diagnostic, err
	}
	return raw, nil
}

// Node wrappers come after standalone executables. Preserve caller PATH order
// for other launchers (which may deliberately wrap a native binary).
func nodeWrapper(path string) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = path
	}
	switch strings.ToLower(filepath.Ext(real)) {
	case ".js", ".cjs", ".mjs", ".cmd", ".bat":
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var head [2048]byte
	n, _ := f.Read(head[:])
	body := string(head[:n])
	return strings.HasPrefix(body, "#!") && (strings.Contains(body, "node") || strings.Contains(body, "pi_release_bin"))
}

func ManagedRoot(root string) string {
	if root == "" {
		root = os.Getenv("SM_CLI_INSTALL_ROOT")
	}
	if root != "" {
		root, _ = filepath.Abs(root)
	}
	return root
}

func LookPath(agent string) (string, error) {
	candidate, err := Resolve(context.Background(), agent, "", nil)
	return candidate.Path, err
}

func Resolve(ctx context.Context, agent, root string, log ProbeLog) (Candidate, error) {
	root = ManagedRoot(root)
	paths := candidates(agent, root)
	if len(paths) == 0 {
		return Candidate{}, fmt.Errorf("%s: %w", agent, exec.ErrNotFound)
	}
	var key strings.Builder
	key.WriteString(root + "\x00" + agent + "\x00" + os.Getenv("PATH") + "\x00" + os.Getenv("XDG_DATA_HOME"))
	for _, path := range paths {
		info, _ := os.Stat(path)
		real, _ := filepath.EvalSymlinks(path)
		fmt.Fprintf(&key, "\x00%s:%s", path, real)
		if info != nil {
			fmt.Fprintf(&key, ":%d:%d", info.Size(), info.ModTime().UnixNano())
		}
	}
	selections.Lock()
	cached, ok := selections.items[key.String()]
	selections.Unlock()
	if ok {
		return cached, nil
	}
	type probeResult struct {
		raw string
		err error
	}
	results := make([]probeResult, len(paths))
	probe := func(i int) {
		raw, err := Probe(ctx, paths[i], DiscoveryTimeout, log)
		results[i] = probeResult{raw, err}
	}
	managedCodex := root != "" && agent == "codex"
	if managedCodex {
		var wg sync.WaitGroup
		for i := range paths {
			wg.Go(func() { probe(i) })
		}
		wg.Wait()
	}
	var selected Candidate
	var firstErr, nativeErr error
	var selectedStable string
	for i, p := range paths {
		if ctx.Err() != nil {
			if firstErr == nil {
				firstErr = ctx.Err()
			}
			break
		}
		if !managedCodex {
			probe(i)
		}
		r := results[i]
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			if nativeErr == nil && r.raw != "" {
				nativeErr = r.err
			}
			continue
		}
		if !managedCodex {
			selected = Candidate{Path: p, Version: r.raw}
			break
		}
		// Within a distribution type prefer the newest stable managed Codex.
		if selected.Path != "" && !nodeWrapper(selected.Path) && nodeWrapper(p) {
			break
		}
		stable, err := StableVersion(r.raw)
		if err != nil {
			if versionPattern.MatchString(r.raw) {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if selected.Path == "" {
				selected = Candidate{Path: p, Version: r.raw}
			}
			continue
		}
		cmpVersion, _ := CompareVersions(stable, selectedStable)
		if selectedStable == "" || cmpVersion > 0 {
			selected = Candidate{Path: p, Version: stable}
			selectedStable = stable
		}
	}
	if nativeErr != nil {
		firstErr = nativeErr
	}
	if selected.Path == "" {
		return Candidate{Path: paths[0]}, firstErr
	}
	if firstErr != nil {
		selected.Warning = firstErr.Error()
	}
	selections.Lock()
	selections.items[key.String()] = selected
	selections.Unlock()
	return selected, nil
}

// ActiveDir is the link selecting the managed version of agent under root.
func ActiveDir(root, agent string) string {
	return filepath.Join(root, "active", agent)
}

// ManagedExecutables lists executable paths, relative to a version directory,
// that the managed installers produce.
func ManagedExecutables(agent string) []string {
	if runtime.GOOS == "windows" {
		return []string{filepath.Join("bin", agent+".exe"), agent + ".cmd"}
	}
	return []string{filepath.Join("bin", agent)}
}

func candidates(agent, root string) []string {
	name := agent
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	var paths []string
	seen := map[string]bool{}
	add := func(path string) {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() || (runtime.GOOS != "windows" && info.Mode()&0111 == 0) {
			return
		}
		path, _ = filepath.Abs(path)
		real, err := filepath.EvalSymlinks(path)
		// Windows can open a junction child even when EvalSymlinks cannot
		// normalize its target. Keep the usable spelling in that case.
		if err != nil {
			real = path
		}
		if seen[real] {
			return
		}
		seen[real] = true
		paths = append(paths, path)
	}
	if root != "" {
		for _, rel := range ManagedExecutables(agent) {
			add(filepath.Join(ActiveDir(root, agent), rel))
		}
	}
	if agent == "pi" {
		for _, rel := range ManagedExecutables(agent) {
			add(filepath.Join(ActiveDir(UserInstallRoot(), agent), rel))
		}
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(dir) {
			add(filepath.Join(dir, name))
			if runtime.GOOS == "windows" {
				add(filepath.Join(dir, agent+".cmd"))
			}
		}
	}
	for _, p := range fallbackPaths(agent, runtime.GOOS) {
		add(p)
	}
	// GUI applications inherit the system PATH but usually omit Homebrew.
	if runtime.GOOS == "darwin" && slices.Contains(filepath.SplitList(os.Getenv("PATH")), "/usr/bin") {
		add(filepath.Join("/opt/homebrew/bin", name))
		add(filepath.Join("/usr/local/bin", name))
	}
	wrapper := map[string]int{}
	for _, p := range paths {
		if nodeWrapper(p) {
			wrapper[p] = 1
		}
	}
	slices.SortStableFunc(paths, func(a, b string) int { return cmp.Compare(wrapper[a], wrapper[b]) })
	return paths
}

// unixFallbackDirs are per-agent install dirs under home, after ~/.local/bin,
// that native installers use but may leave off PATH.
var unixFallbackDirs = map[string][][]string{
	"claude": {{".claude", "bin"}, {".claude", "local"}},
	"agy":    {{".antigravity", "antigravity", "bin"}},
}

func fallbackPaths(agent, goos string) []string {
	home := os.Getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if goos != "windows" {
		if home == "" {
			return nil
		}
		paths := []string{filepath.Join(home, ".local", "bin", agent)}
		for _, dir := range unixFallbackDirs[agent] {
			paths = append(paths, filepath.Join(append([]string{home}, append(dir, agent)...)...))
		}
		return paths
	}
	userProfile := os.Getenv("USERPROFILE")
	if userProfile == "" {
		userProfile = home
	}
	localAppData := os.Getenv("LOCALAPPDATA")
	appData := os.Getenv("APPDATA")
	var paths []string
	if userProfile != "" {
		paths = append(paths,
			filepath.Join(userProfile, ".local", "bin", agent+".exe"),
			filepath.Join(userProfile, ".local", "bin", agent+".cmd"),
		)
	}
	if localAppData != "" {
		switch agent {
		case "codex":
			paths = append(paths, filepath.Join(localAppData, "Programs", "OpenAI", "Codex", "bin", "codex.exe"))
		case "agy":
			paths = append(paths, filepath.Join(localAppData, "agy", "bin", "agy.exe"), filepath.Join(localAppData, "Programs", "Antigravity", "bin", "agy.exe"))
		case "pi":
			paths = append(paths, filepath.Join(localAppData, "sessionman", "node", "pi.cmd"))
		}
	}
	if appData != "" {
		paths = append(paths, filepath.Join(appData, "npm", agent+".cmd"))
	}
	return paths
}

// Snapshot records executable identities before invoking a native installer.
func Snapshot(agent string) map[string]os.FileInfo {
	before := map[string]os.FileInfo{}
	for _, p := range candidates(agent, "") {
		before[p], _ = os.Stat(p)
	}
	return before
}

// Installed probes changed candidates first, including installations outside PATH.
func Installed(ctx context.Context, agent, version string, before map[string]os.FileInfo) (Candidate, error) {
	paths := candidates(agent, "")
	var changed []string
	for _, p := range paths {
		info, err := os.Stat(p)
		old := before[p]
		if err == nil && (old == nil || !os.SameFile(old, info) || !old.ModTime().Equal(info.ModTime()) || old.Size() != info.Size()) {
			changed = append(changed, p)
		}
	}
	if len(changed) > 0 {
		paths = changed
	}
	var firstErr error
	pinned, _ := StableVersion(strings.TrimPrefix(version, "rust-"))
	for _, p := range paths {
		raw, err := Probe(ctx, p, DiscoveryTimeout, nil)
		if err == nil && pinned != "" {
			if cmp, e := CompareVersions(pinned, raw); e != nil || cmp != 0 {
				err = fmt.Errorf("%s has version %s, expected %s", p, raw, version)
			}
		}
		if err == nil {
			return Candidate{Path: p, Version: raw}, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return Candidate{}, firstErr
	}
	return Candidate{}, fmt.Errorf("%s: %w", agent, exec.ErrNotFound)
}

// UserInstallRoot holds standalone releases when no managed root was requested.
func UserInstallRoot() string {
	dir := os.Getenv("XDG_DATA_HOME")
	if runtime.GOOS == "windows" {
		dir = os.Getenv("LOCALAPPDATA")
	}
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(dir, "sessionman", "cli")
}
