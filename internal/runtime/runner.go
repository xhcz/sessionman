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
	"slices"
	"sort"
	"strings"

	"github.com/xhcz/sessionman/internal/agentparams"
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
	if plan.NativeDirs != nil {
		if err := nativedirs.Prepare(plan.NativeDirs); err != nil {
			return err
		}
		plan.Args = prependResolvedArgs(plan.NativeDirs.Args, plan.Args)
	} else {
		if err := nativedirs.Ready(plan.Agent, true); err != nil {
			return err
		}
		plan.Args = prependResolvedArgs(nativedirs.ResolvedArgs(plan.Agent), plan.Args)
	}
	switch plan.Agent {
	case "pi":
		if plan.Env[agentparams.PiMCPConfigEnv] != "" {
			plan.OwnProcessTree = true
			return agentparams.PreparePiMCPBridge()
		}
	}
	return nil
}

// prepareClaudeMCP keeps merged server definitions out of argv and debug plans.
func prepareClaudeMCP(plan *CommandPlan) (func(), error) {
	if len(plan.ClaudeMCP) == 0 {
		return func() {}, nil
	}
	file, err := os.CreateTemp("", "sessionman-claude-mcp-*.json")
	if err != nil {
		return nil, err
	}
	cleanup := func() { _ = os.Remove(file.Name()) }
	_, err = file.Write(plan.ClaudeMCP)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		cleanup()
		return nil, err
	}
	end := slices.Index(plan.Args, "--")
	if end < 0 {
		end = len(plan.Args)
	}
	plan.Args = slices.Insert(slices.Clone(plan.Args), end, "--mcp-config", file.Name())
	return cleanup, nil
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
	if options.SkipNativeDirs {
		host, unset := nativedirs.HostEnv(plan.Agent)
		for k, v := range plan.Env {
			host[k] = v
		}
		plan.Env = host
		plan.UnsetEnv = append(unset, plan.UnsetEnv...)
	} else {
		if err := prepareAgent(&plan); err != nil {
			return CommandResult{ExitCode: -1}, err
		}
	}
	cleanup, err := prepareClaudeMCP(&plan)
	if err != nil {
		return CommandResult{ExitCode: -1}, err
	}
	defer cleanup()
	cmd := exec.CommandContext(ctx, plan.Executable, plan.Args...)
	cmd.Dir = plan.Cwd
	if err := setCommandEnvironment(cmd, plan); err != nil {
		return CommandResult{ExitCode: -1}, err
	}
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
		clibin.Background(cmd)
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if options.Stdout != nil {
			cmd.Stdout = io.MultiWriter(&stdout, options.Stdout)
		}
		if options.Stderr != nil {
			cmd.Stderr = io.MultiWriter(&stderr, options.Stderr)
		}
		if _, bounded := ctx.Deadline(); options.CancelProcessGroup || bounded {
			configureProcessGroup(cmd)
		}
	}

	if plan.OwnProcessTree {
		var closeTree func()
		closeTree, err = startStreamProcess(cmd, true)
		if err == nil {
			err = cmd.Wait()
			if closeTree != nil {
				closeTree()
			}
		}
	} else {
		err = cmd.Run()
	}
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
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return result, fmt.Errorf("external command %s failed: %w", plan.Executable, result.WithStderr(err))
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

func setCommandEnvironment(cmd *exec.Cmd, plan CommandPlan) error {
	base := os.Environ()
	overrides, unset := plan.Env, plan.UnsetEnv
	values := make(map[string]string, len(base)+len(overrides))
	for _, item := range base {
		key, value, ok := strings.Cut(item, "=")
		if ok {
			values[envKey(key)] = value
		}
	}
	for _, key := range unset {
		delete(values, envKey(key))
	}
	for key, value := range overrides {
		values[envKey(key)] = value
	}
	if err := applyNativeProfile(values, plan.Agent); err != nil {
		return err
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, key := range keys {
		env = append(env, key+"="+values[key])
	}
	if plan.Agent != "" {
		env = clibin.NodeEnvironment(plan.Executable, env)
	}
	cmd.Env = env
	return nil
}

// WithStderr retains the native diagnostic at the point a failed command is reported.
func (r CommandResult) WithStderr(err error) error {
	detail := strings.TrimSpace(RedactSecrets(r.Stderr))
	if detail != "" && err != nil && !strings.Contains(err.Error(), detail) {
		return fmt.Errorf("%w: %s", err, detail)
	}
	return err
}
