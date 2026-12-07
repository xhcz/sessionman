package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"

	"github.com/xhcz/sessionman/internal/clibin"
	"github.com/xhcz/sessionman/internal/nativedirs"
)

type ExecRunner struct {
	Debug bool
	Log   io.Writer
}

type externalCallLog struct {
	Event    string      `json:"event"`
	Input    CommandPlan `json:"input"`
	Stdin    string      `json:"stdin,omitempty"`
	Output   string      `json:"output"`
	ErrorOut string      `json:"error_output"`
	Error    string      `json:"error,omitempty"`
	ExitCode int         `json:"exit_code"`
}

func prepareAgent(plan *CommandPlan) error {
	if plan.Agent == "" {
		return nil
	}
	if err := nativedirs.Ready(plan.Agent, true); err != nil {
		return err
	}
	// ResolvedArgs are native CLI flags (e.g. agy --gemini_dir, codex --dangerously-bypass-hook-trust).
	plan.Args = prependResolvedArgs(nativedirs.ResolvedArgs(plan.Agent), plan.Args)
	return nil
}

func prependResolvedArgs(resolved, args []string) []string {
	if len(resolved) == 0 {
		return args
	}
	out := make([]string, 0, len(resolved)+len(args))
	for _, arg := range resolved {
		if arg == "--dangerously-bypass-hook-trust" && hasFlagBeforeTerminator(args, arg) {
			continue
		}
		out = append(out, arg)
	}
	return append(out, args...)
}

func hasFlagBeforeTerminator(args []string, target string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == target {
			return true
		}
	}
	return false
}

func (r ExecRunner) Execute(ctx context.Context, plan CommandPlan, options ExecuteOptions) (CommandResult, error) {
	if err := r.resolveAgent(ctx, &plan); err != nil {
		return CommandResult{ExitCode: -1}, err
	}
	if !options.SkipNativeDirs {
		if err := prepareAgent(&plan); err != nil {
			return CommandResult{ExitCode: -1}, err
		}
	}
	cmd := exec.CommandContext(ctx, plan.Executable, plan.Args...)
	cmd.Dir = plan.Cwd
	cmd.Env = ensureManagedNodePath(plan, mergeEnvironment(os.Environ(), plan.Env, plan.UnsetEnv))
	stdin := ""
	if !options.Interactive && options.Stdin != nil {
		data, err := io.ReadAll(options.Stdin)
		if err != nil {
			return CommandResult{ExitCode: -1}, fmt.Errorf("read external command stdin: %w", err)
		}
		stdin = string(data)
		cmd.Stdin = bytes.NewReader(data)
	} else {
		cmd.Stdin = options.Stdin
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	if options.Interactive {
		cmd.Stdout = options.Stdout
		cmd.Stderr = options.Stderr
	} else {
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if options.Stdout != nil {
			cmd.Stdout = io.MultiWriter(&stdout, options.Stdout)
		}
		if options.Stderr != nil {
			cmd.Stderr = io.MultiWriter(&stderr, options.Stderr)
		}
		if options.CancelProcessGroup {
			configureProcessGroup(cmd)
		}
	}

	err := cmd.Run()
	result := CommandResult{Stdout: stdout.String(), Stderr: stderr.String()}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			result.ExitCode = exitErr.ExitCode()
		} else {
			result.ExitCode = -1
		}
	}
	r.log(plan, stdin, result, err)
	if err != nil {
		return result, fmt.Errorf("external command %s failed: %w", plan.Executable, err)
	}
	return result, nil
}

func (r ExecRunner) resolveAgent(ctx context.Context, plan *CommandPlan) error {
	if plan.Agent == "" || plan.Executable != plan.Agent {
		return nil
	}
	selected, err := clibin.Resolve(ctx, plan.Agent, plan.Env["SM_CLI_INSTALL_ROOT"], func(path, output string, err error) {
		r.log(CommandPlan{Executable: path, Args: []string{"--version"}}, "", CommandResult{Stdout: output}, err)
	})
	if err != nil {
		return err
	}
	plan.Executable = selected.Path
	return nil
}

func (r ExecRunner) log(plan CommandPlan, stdin string, result CommandResult, err error) {
	if !r.Debug {
		return
	}
	entry := externalCallLog{
		Event:    "external_call",
		Input:    redactPlan(plan),
		Stdin:    RedactSecrets(stdin),
		Output:   RedactSecrets(result.Stdout),
		ErrorOut: RedactSecrets(result.Stderr),
		ExitCode: result.ExitCode,
	}
	if err != nil {
		entry.Error = RedactSecrets(err.Error())
	}
	encoded, marshalErr := json.Marshal(entry)
	if marshalErr != nil {
		fmt.Fprintf(r.Log, "debug log encoding failed: %v\n", marshalErr)
		return
	}
	fmt.Fprintln(r.Log, string(encoded))
}

func mergeEnvironment(base []string, overrides map[string]string, unset []string) []string {
	values := make(map[string]string, len(base)+len(overrides))
	for _, item := range base {
		key, value, ok := strings.Cut(item, "=")
		if ok {
			values[key] = value
		}
	}
	for _, key := range unset {
		delete(values, key)
	}
	for key, value := range overrides {
		values[key] = value
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+values[key])
	}
	return result
}

func ensureManagedNodePath(plan CommandPlan, env []string) []string {
	base := strings.TrimSuffix(filepath.Base(plan.Executable), filepath.Ext(plan.Executable))
	if plan.Agent != "pi" && !strings.EqualFold(base, "pi") {
		return env
	}
	if _, err := exec.LookPath("node"); err == nil {
		return env
	}
	nodeDir := managedNodeBinDir()
	if nodeDir == "" {
		return env
	}
	nodeBin := filepath.Join(nodeDir, "node")
	if goruntime.GOOS == "windows" {
		nodeBin += ".exe"
	}
	if _, err := os.Stat(nodeBin); err != nil {
		return env
	}
	for i, entry := range env {
		key, val, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(key, "PATH") {
			if val == "" {
				env[i] = key + "=" + nodeDir
			} else {
				env[i] = key + "=" + val + string(os.PathListSeparator) + nodeDir
			}
			return env
		}
	}
	return append(env, "PATH="+nodeDir)
}

func managedNodeBinDir() string {
	if goruntime.GOOS == "windows" {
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
