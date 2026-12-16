package clibin

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// NodePath locates the runtime for a selected npm CLI, including GUI launches
// where neither npm nor node is on the inherited PATH.
func NodePath(cli string) (string, error) {
	name := "node"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	dirs := []string{filepath.Dir(cli)}
	// A symlink outside an npm prefix may point into its lib/node_modules.
	if real, err := filepath.EvalSymlinks(cli); err == nil {
		if prefix, _, ok := strings.Cut(filepath.ToSlash(real), "/lib/node_modules/"); ok {
			dirs = append(dirs, filepath.Join(filepath.FromSlash(prefix), "bin"))
		}
	}
	if path, err := exec.LookPath(name); err == nil {
		dirs = append(dirs, filepath.Dir(path))
	}
	dirs = append(dirs, managedNodeBinDir())
	if runtime.GOOS == "windows" {
		dirs = append(dirs, filepath.Join(os.Getenv("ProgramFiles"), "nodejs"), filepath.Join(os.Getenv("ProgramFiles(x86)"), "nodejs"))
	}
	if runtime.GOOS == "darwin" {
		dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
	}
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			continue
		}
		path := filepath.Join(dir, name)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode()&0111 != 0) {
			return path, nil
		}
	}
	return "", fmt.Errorf("locate Node.js for %s: %w", cli, exec.ErrNotFound)
}

func NodeEnvironment(cli string, env []string) []string {
	name := strings.ToLower(filepath.Base(cli))
	if name != "node" && name != "node.exe" && !nodeWrapper(cli) {
		return env
	}
	node, err := NodePath(cli)
	if err != nil {
		return env
	}
	dir := filepath.Dir(node)
	for i, item := range env {
		k, v, ok := strings.Cut(item, "=")
		if ok && strings.EqualFold(k, "PATH") {
			env[i] = k + "=" + dir + string(os.PathListSeparator) + v
			return env
		}
	}
	return append(env, "PATH="+dir)
}

func managedNodeBinDir() string {
	if runtime.GOOS == "windows" {
		localAppData := os.Getenv("LOCALAPPDATA")
		if localAppData == "" {
			return ""
		}
		return filepath.Join(localAppData, "sessionman", "node")
	}
	dataHome := os.Getenv("XDG_DATA_HOME")
	if dataHome == "" {
		home := os.Getenv("HOME")
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home == "" {
			return ""
		}
		dataHome = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(dataHome, "sessionman", "node", "bin")
}
