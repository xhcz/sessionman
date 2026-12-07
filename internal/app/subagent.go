package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/drivers"
	"github.com/xhcz/sessionman/internal/runtime"
)

func (a App) execAgent(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sm agent exec <agy|claude|codex|pi> [--model <model>] [--resume <session-id>] [--cwd <path>] [--dry-run] < prompt.txt")
	}
	agent, err := a.Registry.Get(args[0])
	if err != nil {
		return err
	}
	if !hasCapability(agent.Capabilities, runtime.CapabilityExec) {
		return fmt.Errorf("%s does not support agent exec", agent.ID)
	}
	resume, cwd := "", ""
	request := runtime.RunRequest{}
	dryRun := false
	for i := 1; i < len(args); i++ {
		if handled, err := parseRunOption(args, &i, &request); handled || err != nil {
			if err != nil {
				return err
			}
			continue
		}
		option := args[i]
		switch option {
		case "--dry-run":
			dryRun = true
		case "--resume", "--cwd":
			i++
			if i == len(args) || strings.TrimSpace(args[i]) == "" {
				return fmt.Errorf("%s requires a value", option)
			}
			switch option {
			case "--resume":
				resume = args[i]
			case "--cwd":
				cwd = args[i]
			}
		default:
			return fmt.Errorf("unknown exec option %q", option)
		}
	}
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return err
		}
	}
	cwd, err = filepath.Abs(cwd)
	if err != nil {
		return err
	}
	info, err := os.Stat(cwd)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("working directory %s is not a directory", cwd)
	}
	request.Cwd, request.Session = cwd, resume
	plan, err := drivers.Plan(args[0], agentparams.Exec, request)
	if err != nil {
		return err
	}
	if args[0] == "agy" {
		prepareAgyNativePlan("agy", &plan)
	}
	if dryRun {
		return writeStructured(a.Stdout, plan, a.structuredDefault())
	}
	if err := a.rejectStructuredNative("agent exec", false); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	input := a.Stdin
	if args[0] == "agy" {
		prompt, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		input = agyPromptInput(string(prompt))
	}
	result, err := a.Runner.Execute(ctx, plan, runtime.ExecuteOptions{Stdin: input, Stdout: a.Stdout, Stderr: a.Stderr, CancelProcessGroup: true})
	if err != nil {
		return &ExitError{Code: result.ExitCode, Err: err}
	}
	return nil
}
