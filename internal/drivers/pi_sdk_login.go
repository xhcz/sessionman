package drivers

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xhcz/sessionman/internal/clibin"
	"github.com/xhcz/sessionman/internal/runtime"
)

//go:embed pi_sdk_login.mjs
var piSDKLoginScript string

type PiSDKAuth struct {
	NativeAuth
}

func (d PiSDKAuth) PlanLogin() runtime.AuthPlan {
	return runtime.AuthPlan{Command: runtime.CommandPlan{Executable: "pi", Args: []string{"auth", "login", "<provider>"}}}
}

func (d PiSDKAuth) Login(ctx context.Context, runner runtime.Runner, options runtime.ExecuteOptions) (runtime.CommandResult, error) {
	binary, err := clibin.Resolve(ctx, "pi", "", nil)
	if err != nil {
		return runtime.CommandResult{ExitCode: -1}, err
	}
	if sdk := piSDKPath(binary.Path); sdk != "" {
		return runPiSDK(ctx, runner, binary.Path, sdk, "login", options)
	}
	// The standalone distribution embeds its JS runtime. The native login
	// command needs the provider ID before it can start its OAuth dialogue.
	return piProviderCommand(ctx, runner, options, binary.Path, "login")
}

func (PiSDKAuth) Logout(ctx context.Context, runner runtime.Runner, options runtime.ExecuteOptions) (runtime.CommandResult, error) {
	return piProviderCommand(ctx, runner, options, "pi", "logout")
}

func piProviderCommand(ctx context.Context, runner runtime.Runner, options runtime.ExecuteOptions, binary, verb string) (runtime.CommandResult, error) {
	fmt.Fprint(options.Stdout, "Select a Pi subscription provider (for example openai-codex or github-copilot): ")
	var id string
	if _, err := fmt.Fscanln(options.Stdin, &id); err != nil {
		return runtime.CommandResult{ExitCode: -1}, fmt.Errorf("read Pi subscription provider: %w", err)
	}
	if strings.HasPrefix(id, "-") {
		return runtime.CommandResult{ExitCode: -1}, fmt.Errorf("invalid provider %q", id)
	}
	options.SkipNativeDirs = true
	return runner.Execute(ctx, runtime.CommandPlan{Agent: "pi", Executable: binary, Args: []string{"auth", verb, id}}, options)
}

func runPiSDK(ctx context.Context, runner runtime.Runner, binary, sdk, mode string, options runtime.ExecuteOptions) (runtime.CommandResult, error) {
	node, err := clibin.NodePath(binary)
	if err != nil {
		return runtime.CommandResult{ExitCode: -1}, err
	}
	options.SkipNativeDirs = true
	return runner.Execute(ctx, runtime.CommandPlan{Agent: "pi", Executable: node, Args: []string{"--input-type=module", "-e", piSDKLoginScript, mode}, Env: map[string]string{"SM_PI_SDK": sdk}}, options)
}
func (PiSDKAuth) SupportsStatus() bool { return true }
func (PiSDKAuth) Status(ctx context.Context, runner runtime.Runner) (runtime.AuthStatus, error) {
	binary, err := clibin.Resolve(ctx, "pi", "", nil)
	if err != nil {
		return runtime.AuthStatus{}, err
	}
	sdk := piSDKPath(binary.Path)
	if sdk == "" {
		return standalonePiAuth(ctx, runner, binary.Path)
	}
	res, err := runPiSDK(ctx, runner, binary.Path, sdk, "status", runtime.ExecuteOptions{})
	if err != nil {
		return runtime.AuthStatus{}, fmt.Errorf("read Pi provider authentication: %w", res.WithStderr(err))
	}
	var providers []runtime.AuthProvider
	if err := json.Unmarshal([]byte(res.Stdout), &providers); err != nil {
		return runtime.AuthStatus{}, fmt.Errorf("parse Pi provider authentication: %w", err)
	}
	return runtime.AuthStatus{Supported: true, Providers: providers}, nil
}

func piSDKPath(binary string) string {
	resolved, err := filepath.EvalSymlinks(binary)
	if err != nil {
		resolved = binary
	}
	dir := filepath.Dir(resolved)
	// npm links to dist/{bundle/,}cli.js on Unix. Windows npm launchers
	// are placed in the prefix beside node_modules.
	var paths []string
	if strings.EqualFold(filepath.Ext(resolved), ".cmd") {
		paths = []string{filepath.Join(dir, "node_modules", "@earendil-works", "pi-coding-agent", "dist", "index.js")}
	} else if filepath.Ext(resolved) == ".js" {
		if filepath.Base(dir) == "bundle" {
			dir = filepath.Dir(dir)
		}
		paths = []string{filepath.Join(dir, "index.js")}
	}
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path
		}
	}
	return ""
}
