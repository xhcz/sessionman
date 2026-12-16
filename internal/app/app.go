package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	transcript "github.com/xhcz/sessionman/protocol/transcript"
	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/agentupdate"
	"github.com/xhcz/sessionman/internal/clibin"
	"github.com/xhcz/sessionman/internal/drivers"
	"github.com/xhcz/sessionman/internal/hooks"
	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/presets"
	"github.com/xhcz/sessionman/internal/runtime"
	"github.com/xhcz/sessionman/internal/sessions"
	"github.com/xhcz/sessionman/internal/skills"
	"gopkg.in/yaml.v3"
)

var Version = "0.25.8"

type App struct {
	Registry   drivers.Registry
	Sessions   sessions.Service
	Skills     skills.Service
	Hooks      hooks.Service
	Runner     runtime.Runner
	Stdin      io.Reader
	Stdout     io.Writer
	Stderr     io.Writer
	Output     OutputFormat
	Color      bool
	termWidth  int
	termHeight int
	debug      bool
}

type OutputFormat string

const (
	OutputText OutputFormat = "text"
	OutputJSON OutputFormat = "json"
	OutputYAML OutputFormat = "yaml"
)

func New(debug bool, stdin io.Reader, stdout, stderr io.Writer) App {
	app := App{
		Registry: drivers.NewRegistry(),
		Sessions: sessions.New(),
		Runner:   runtime.ExecRunner{Debug: debug, Log: stderr},
		Stdin:    stdin, Stdout: stdout, Stderr: stderr,
		Color: colorEnabled(stdout),
		debug: debug,
	}
	app.Skills = skills.New(app.Runner)
	app.Hooks = hooks.New()
	return app
}

func (a App) Run(ctx context.Context, args []string) error {
	presets.Migrate(a.presetHome())
	// Report commands also accept the format after the command name.
	if len(args) > 1 && (args[0] == "status" || args[0] == "usage" || (args[0] == "agent" && len(args) > 2 && args[1] == "list")) {
		if last := args[len(args)-1]; last == "--json" || last == "--yaml" {
			args = append([]string{last}, args[:len(args)-1]...)
		}
	}
	output, args, err := parseOutputFormat(args)
	if err != nil {
		return err
	}
	a.Output = output
	includeSubagents := false
	if len(args) > 0 && args[0] == "--include-subagents" {
		includeSubagents = true
		args = args[1:]
	}
	if len(args) == 0 {
		if err := a.rejectStructured("interactive session resume"); err != nil {
			return err
		}
		return a.interactiveResume(ctx, includeSubagents)
	}
	if includeSubagents {
		return fmt.Errorf("--include-subagents is only supported by interactive session resume or session list")
	}
	if args[0] == "--resume" {
		if len(args) != 2 || args[1] == "-" {
			return fmt.Errorf("usage: sm --resume <transcript-file>")
		}
		if err := a.rejectStructured("resume from transcript file"); err != nil {
			return err
		}
		return a.resumeTranscriptFile(ctx, args[1])
	}
	switch args[0] {
	case "help", "-h", "--help":
		if err := a.rejectStructured("help"); err != nil {
			return err
		}
		if len(args) > 1 && args[1] == "session" {
			a.printSessionHelp()
			return nil
		}
		a.printHelp()
		return nil
	case "version", "-v", "--version":
		if a.Output != OutputText {
			return writeStructured(a.Stdout, map[string]string{"version": Version}, a.Output)
		}
		fmt.Fprintf(a.Stdout, "sessionman %s\n", Version)
		return nil
	case "update":
		return a.update(ctx, args[1:])
	case "usage":
		return a.authUsage(ctx, args[1:])
	case "status":
		return a.overview(ctx, args[1:])
	case "agent":
		return a.agent(ctx, args[1:])
	case "auth":
		return a.auth(ctx, args[1:])
	case "session":
		return a.sessions(ctx, args[1:])
	case "last":
		return a.lastSession(ctx, args[1:])
	case "mcp":
		return a.mcp(ctx, args[1:])
	case "wait":
		return a.wait(ctx, args[1:])
	case "skill":
		return a.skill(ctx, args[1:])
	case "hook":
		return a.hook(ctx, args[1:])
	case "preset":
		return a.preset(ctx, args[1:])
	case "convert":
		return a.convert(args[1:])
	default:
		if _, err := a.Registry.Get(args[0]); err == nil {
			return a.runAgent(ctx, args)
		}
		return fmt.Errorf("unknown command %q; run sm help", args[0])
	}
}

func (a App) agent(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return agentUsageError()
	}
	switch args[0] {
	case "list":
		return a.list(ctx, args[1:])
	case "show", "which", "models":
		return a.agentShow(ctx, args[0], args[1:])
	case "install":
		return a.install(ctx, args[1:])
	case "updates", "update":
		return a.agentUpdates(ctx, args[1:], args[0] == "update")
	case "run":
		return a.runAgent(ctx, args[1:])
	case "exec":
		return a.execAgent(ctx, args[1:])
	default:
		return agentUsageError()
	}
}

func agentUsageError() error {
	return fmt.Errorf("usage: sm [--json|--yaml] agent <list|show|install|updates|update|run|exec> [args...]")
}

func (a App) list(ctx context.Context, args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("usage: sm [--json|--yaml] agent list")
	}
	detections := make([]runtime.Detection, 0)
	for _, agent := range a.Registry.All() {
		detections = append(detections, a.detectAgent(ctx, agent))
	}
	if a.Output != OutputText {
		return writeStructured(a.Stdout, detections, a.Output)
	}
	for _, item := range detections {
		status := "not installed"
		if item.Installed {
			status = item.Path
			if item.Version != "" {
				status += " (" + item.Version + ")"
			}
		}
		if item.Error != "" {
			status += " (" + item.Error + ")"
		}
		fmt.Fprintf(a.Stdout, "%-10s %s\n", item.ID, status)
	}
	return nil
}

type agentShowResult struct {
	VersionError string               `json:"version_error,omitempty" yaml:"version_error,omitempty"`
	ModelsError  string               `json:"models_error,omitempty" yaml:"models_error,omitempty"`
	ID           string               `json:"id" yaml:"id"`
	Name         string               `json:"name" yaml:"name"`
	Binary       string               `json:"binary" yaml:"binary"`
	Path         string               `json:"path,omitempty" yaml:"path,omitempty"`
	Capabilities []runtime.Capability `json:"capabilities" yaml:"capabilities"`
	Icon         string               `json:"icon" yaml:"icon"`
	Models       []runtime.Model      `json:"models,omitempty" yaml:"models,omitempty"`
}

func (a App) agentShow(ctx context.Context, verb string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: sm [--json|--yaml] agent show <agent>")
	}
	agent, err := a.Registry.Get(args[0])
	if err != nil {
		return err
	}

	result := agentShowResult{
		ID:           agent.ID,
		Name:         agent.Name,
		Binary:       agent.Binary,
		Capabilities: agent.Capabilities,
		Icon:         drivers.Icon(agent),
	}

	path, pathErr := a.agentPath(ctx, agent.Binary)
	result.Path = path
	if pathErr != nil && path != "" {
		result.VersionError = runtime.RedactSecrets(pathErr.Error())
	}

	// Legacy alias: "which" outputs only the path
	if verb == "which" {
		if err := a.rejectStructured("agent which"); err != nil {
			return err
		}
		if pathErr != nil {
			return fmt.Errorf("locate %s: %w", agent.Name, pathErr)
		}
		fmt.Fprintln(a.Stdout, path)
		return nil
	}

	// Legacy alias: "models" outputs only the model list
	if verb == "models" {
		return a.models(ctx, args)
	}

	if hasCapability(agent.Capabilities, runtime.CapabilityModelList) {
		if models, modelErr := agent.Models.ListModels(ctx, a.Runner); modelErr == nil {
			result.Models = models
		} else {
			result.ModelsError = runtime.RedactSecrets(modelErr.Error())
		}
	}

	if a.Output != OutputText {
		return writeStructured(a.Stdout, result, a.Output)
	}

	fmt.Fprintf(a.Stdout, "Agent: %s (%s)\n", result.Name, result.ID)
	fmt.Fprintf(a.Stdout, "Binary: %s\n", result.Binary)
	if result.Path != "" {
		fmt.Fprintf(a.Stdout, "Path: %s\n", result.Path)
	} else {
		fmt.Fprintf(a.Stdout, "Path: not installed\n")
	}
	if len(result.Capabilities) > 0 {
		caps := make([]string, len(result.Capabilities))
		for i, c := range result.Capabilities {
			caps[i] = string(c)
		}
		fmt.Fprintf(a.Stdout, "Capabilities: %s\n", strings.Join(caps, ", "))
	}
	if len(result.Models) > 0 {
		fmt.Fprintln(a.Stdout, "Models:")
		for _, model := range result.Models {
			if model.DisplayName != "" && model.DisplayName != model.ID {
				fmt.Fprintf(a.Stdout, "  %s\t%s\n", model.ID, model.DisplayName)
			} else {
				fmt.Fprintf(a.Stdout, "  %s\n", model.ID)
			}
		}
	}
	return nil
}

func (a App) install(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sm [--json|--yaml] agent install <agent> [--version <version>] [--dry-run]")
	}
	item, err := a.Registry.Get(args[0])
	if err != nil {
		return err
	}
	var version string
	dryRun := false
	for index := 1; index < len(args); index++ {
		switch args[index] {
		case "--version":
			index++
			if index >= len(args) {
				return fmt.Errorf("--version requires a value")
			}
			version = args[index]
		case "--dry-run":
			dryRun = true
		default:
			return fmt.Errorf("unknown install option %q", args[index])
		}
	}
	plan, err := item.Install.PlanInstall(version)
	if err != nil {
		return err
	}
	if dryRun {
		return writeStructured(a.Stdout, plan, a.structuredDefault())
	}
	out := a.Stdout
	if a.Output != OutputText {
		out = a.Stderr
	}
	var installed clibin.Candidate
	if item.ID == "pi" {
		installed, err = (agentupdate.Service{Runner: a.Runner, Debug: a.debug, Log: a.Stderr}).InstallPi(ctx, version)
	} else {
		before := clibin.Snapshot(item.Binary)
		_, err = a.Runner.Execute(ctx, plan, runtime.ExecuteOptions{Interactive: true, Stdin: a.Stdin, Stdout: out, Stderr: a.Stderr})
		if err != nil {
			return err
		}
		installed, err = clibin.Installed(ctx, item.Binary, version, before)
	}
	if err != nil {
		return fmt.Errorf("verify installed %s: %w", item.ID, err)
	}
	if a.Output != OutputText {
		return writeStructured(a.Stdout, installed, a.Output)
	}
	_, err = fmt.Fprintln(a.Stdout, installed.Path)
	return err
}

func (a App) models(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: sm [--json|--yaml] agent models <agent>")
	}
	agent, err := a.Registry.Get(args[0])
	if err != nil {
		return err
	}
	if agent.Models == nil {
		return fmt.Errorf("%s has no model driver", agent.Name)
	}
	models, err := agent.Models.ListModels(ctx, a.Runner)
	if err != nil {
		return err
	}
	if a.Output != OutputText {
		return writeStructured(a.Stdout, models, a.Output)
	}
	for _, model := range models {
		if model.DisplayName != "" && model.DisplayName != model.ID {
			fmt.Fprintf(a.Stdout, "%s\t%s\n", model.ID, model.DisplayName)
		} else {
			fmt.Fprintln(a.Stdout, model.ID)
		}
	}
	return nil
}

func (a App) runAgent(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sm [--json|--yaml] agent run <agent> [--model <model>] [--effort <level>] [--mode <normal|yolo>] [--user-config <true|false>] [--minimum] [--cwd <path>] [--dry-run] [-- <native args...>]")
	}
	agent, err := a.Registry.Get(args[0])
	if err != nil {
		return err
	}
	if agent.Launch == nil {
		return fmt.Errorf("%s cannot be launched", agent.Name)
	}
	request := runtime.RunRequest{}
	dryRun := false
	for index := 1; index < len(args); index++ {
		if handled, err := parseRunOption(args, &index, &request); handled || err != nil {
			if err != nil {
				return err
			}
			continue
		}
		switch args[index] {
		case "--cwd":
			index++
			if index >= len(args) {
				return fmt.Errorf("--cwd requires a value")
			}
			request.Cwd = args[index]
		case "--dry-run":
			dryRun = true
		default:
			return fmt.Errorf("unknown run option %q; native arguments must follow --", args[index])
		}
	}
	if request.Cwd == "" {
		request.Cwd, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("read working directory: %w", err)
		}
	}
	request.Cwd, err = filepath.Abs(request.Cwd)
	if err != nil {
		return fmt.Errorf("resolve working directory: %w", err)
	}
	info, err := os.Stat(request.Cwd)
	if err != nil {
		return fmt.Errorf("read working directory %s: %w", request.Cwd, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("working directory %s is not a directory", request.Cwd)
	}
	if err := injectBuiltinMCP(agent.ID, &request); err != nil {
		return err
	}
	plan, err := agent.Launch.PlanRun(request)
	if err == nil {
		prepareAgyNativePlan(agent.ID, &plan)
	}
	if err != nil {
		return err
	}
	if dryRun {
		return writeStructured(a.Stdout, plan, a.structuredDefault())
	}
	if err := a.rejectStructuredNative("agent run", dryRun); err != nil {
		return err
	}
	if _, err := a.agentPath(ctx, agent.Binary); err != nil {
		return fmt.Errorf("locate %s: %w", agent.Name, err)
	}
	result, err := a.executeTrackedSession(ctx, plan, runtime.ExecuteOptions{Interactive: true, Stdin: a.Stdin, Stdout: a.Stdout, Stderr: a.Stderr}, "")
	if err != nil {
		return &ExitError{Code: result.ExitCode, Err: err}
	}
	return nil
}

func (a App) auth(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return authUsageError()
	}
	// "auth list" and "auth usage" do not require an agent argument
	if args[0] == "list" {
		return a.authList(ctx, args[1:])
	}
	if args[0] == "usage" {
		return a.authUsage(ctx, args[1:])
	}
	if len(args) < 2 {
		return authUsageError()
	}
	agent, err := a.Registry.Get(args[1])
	if err != nil {
		return err
	}
	if agent.Auth == nil {
		return fmt.Errorf("%s has no auth driver", agent.Name)
	}
	if args[0] == "show" || args[0] == "status" {
		if len(args) != 2 {
			return fmt.Errorf("usage: sm [--json|--yaml] auth show <agent>")
		}
		if !agent.Auth.SupportsStatus() {
			return a.writeAuthStatus(runtime.AuthStatus{Agent: agent.ID, Supported: false, Providers: []runtime.AuthProvider{}})
		}
		if _, err := a.agentPath(ctx, agent.Binary); err != nil {
			return fmt.Errorf("locate %s: %w", agent.Name, err)
		}
		status, err := agent.Auth.Status(ctx, a.Runner)
		if err != nil {
			return err
		}
		status.Agent = agent.ID
		return a.writeAuthStatus(status)
	}
	if args[0] != "login" && args[0] != "logout" {
		return authUsageError()
	}
	dryRun := false
	for _, arg := range args[2:] {
		if arg != "--dry-run" {
			return fmt.Errorf("unknown auth option %q", arg)
		}
		dryRun = true
	}
	var plan runtime.AuthPlan
	if args[0] == "login" {
		plan = agent.Auth.PlanLogin()
	} else {
		if !agent.Auth.SupportsLogout() {
			return fmt.Errorf("%s does not expose a verified native logout flow", agent.Name)
		}
		plan = agent.Auth.PlanLogout()
	}
	if dryRun {
		return writeStructured(a.Stdout, plan, a.structuredDefault())
	}
	if err := a.rejectStructuredNative("auth "+args[0], dryRun); err != nil {
		return err
	}
	if _, err := a.agentPath(ctx, agent.Binary); err != nil {
		return fmt.Errorf("locate %s: %w", agent.Name, err)
	}
	if plan.Instruction != "" {
		fmt.Fprintln(a.Stderr, plan.Instruction)
	}
	options := runtime.ExecuteOptions{Interactive: true, SkipNativeDirs: true, Stdin: a.Stdin, Stdout: a.Stdout, Stderr: a.Stderr}
	var result runtime.CommandResult
	if args[0] == "login" {
		if executor, ok := agent.Auth.(drivers.LoginExecutor); ok {
			result, err = executor.Login(ctx, a.Runner, options)
		} else {
			result, err = a.Runner.Execute(ctx, plan.Command, options)
		}
	} else if executor, ok := agent.Auth.(drivers.LogoutExecutor); ok {
		result, err = executor.Logout(ctx, a.Runner, options)
	} else {
		result, err = a.Runner.Execute(ctx, plan.Command, options)
	}
	if err != nil {
		return &ExitError{Code: result.ExitCode, Err: err}
	}
	return nil
}

func (a App) authList(ctx context.Context, args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("usage: sm [--json|--yaml] auth list")
	}
	type authListEntry struct {
		Error     string                 `json:"error,omitempty" yaml:"error,omitempty"`
		Agent     string                 `json:"agent" yaml:"agent"`
		Installed bool                   `json:"installed" yaml:"installed"`
		Status    string                 `json:"status" yaml:"status"`
		Providers []runtime.AuthProvider `json:"providers,omitempty" yaml:"providers,omitempty"`
	}
	var entries []authListEntry
	for _, agent := range a.Registry.All() {
		entry := authListEntry{Agent: agent.ID}
		if path, err := a.agentPath(ctx, agent.Binary); err != nil {
			entry.Status = "not_installed"
			if path != "" {
				entry.Installed = true
				entry.Status = "error"
				entry.Error = runtime.RedactSecrets(err.Error())
			}
			entries = append(entries, entry)
			continue
		}
		entry.Installed = true
		if agent.Auth == nil || !agent.Auth.SupportsStatus() {
			entry.Status = "unknown"
			entries = append(entries, entry)
			continue
		}
		status, err := agent.Auth.Status(ctx, a.Runner)
		if err != nil {
			entry.Status = "error"
			entry.Error = runtime.RedactSecrets(err.Error())
			entries = append(entries, entry)
			continue
		}
		if len(status.Providers) == 0 {
			entry.Status = "not_logged_in"
		} else {
			entry.Status = "logged_in"
			entry.Providers = status.Providers
		}
		entries = append(entries, entry)
	}
	if a.Output != OutputText {
		return writeStructured(a.Stdout, entries, a.Output)
	}
	for _, entry := range entries {
		if len(entry.Providers) > 0 {
			for _, p := range entry.Providers {
				details := []string{}
				if p.Method != "" {
					details = append(details, p.Method)
				}
				if p.Subscription != "" {
					details = append(details, p.Subscription)
				}
				line := fmt.Sprintf("%-10s %s", entry.Agent, p.ID)
				if len(details) > 0 {
					line += " (" + strings.Join(details, ", ") + ")"
				}
				fmt.Fprintln(a.Stdout, line)
			}
		} else {
			fmt.Fprintf(a.Stdout, "%-10s %s\n", entry.Agent, strings.TrimSpace(entry.Status+" "+entry.Error))
		}
	}
	return nil
}

func authUsageError() error {
	return fmt.Errorf("usage: sm [--json|--yaml] auth <list|show|usage|login|logout> [args...]")
}

func (a App) writeAuthStatus(status runtime.AuthStatus) error {
	if a.Output != OutputText {
		return writeStructured(a.Stdout, status, a.Output)
	}
	if !status.Supported {
		fmt.Fprintf(a.Stdout, "%s\tunsupported\n", status.Agent)
		return nil
	}
	if len(status.Providers) == 0 {
		fmt.Fprintf(a.Stdout, "%s\tnot logged in\n", status.Agent)
		return nil
	}
	for _, provider := range status.Providers {
		details := []string{}
		if provider.Method != "" {
			details = append(details, provider.Method)
		}
		if provider.Subscription != "" {
			details = append(details, provider.Subscription)
		}
		fmt.Fprintf(a.Stdout, "%s\t%s", status.Agent, provider.ID)
		if len(details) > 0 {
			fmt.Fprintf(a.Stdout, " (%s)", strings.Join(details, ", "))
		}
		fmt.Fprintln(a.Stdout)
	}
	return nil
}

func (a App) sessions(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return sessionUsageError()
	}
	switch args[0] {
	case "help", "-h", "--help":
		if err := a.rejectStructured("help"); err != nil {
			return err
		}
		a.printSessionHelp()
		return nil
	case "list":
		return a.sessionList(args[1:])
	case "show", "info":
		return a.sessionInfo(args[1:])
	case "resume":
		return a.sessionResume(ctx, args[1:])
	case "export":
		return a.sessionExport(args[1:])
	case "import":
		return a.sessionImport(ctx, args[1:])
	case "continue":
		return a.sessionContinue(ctx, args[1:])
	case "__continue-daemon":
		return a.sessionContinueDaemon(ctx, args[1:])
	default:
		return sessionUsageError()
	}
}

func (a App) sessionList(args []string) error {
	options := sessions.ListOptions{Limit: 10, Sort: "date"}
	for index := 0; index < len(args); index++ {
		switch args[index] {
		case "--source":
			index++
			if index >= len(args) {
				return fmt.Errorf("--source requires a value")
			}
			options.Agent = args[index]
		case "--workspace":
			index++
			if index >= len(args) {
				return fmt.Errorf("--workspace requires a value")
			}
			options.Workspace = args[index]
		case "--all":
			options.All = true
		case "--include-subagents":
			options.IncludeSubagents = true
		case "--limit":
			index++
			if index >= len(args) {
				return fmt.Errorf("--limit requires a value")
			}
			limit, err := strconv.Atoi(args[index])
			if err != nil || limit < 0 {
				return fmt.Errorf("--limit must be a non-negative integer")
			}
			options.Limit = limit
		case "--sort":
			index++
			if index >= len(args) {
				return fmt.Errorf("--sort requires a value")
			}
			options.Sort = args[index]
		default:
			return fmt.Errorf("unknown session list option %q", args[index])
		}
	}
	if options.All && options.Workspace != "" {
		return fmt.Errorf("--all and --workspace are mutually exclusive")
	}
	if options.Agent != "" {
		if err := nativedirs.Ready(options.Agent, false); err != nil {
			return fmt.Errorf("%s blocked: %w", options.Agent, err)
		}
	}
	items, err := a.Sessions.List(options)
	if err != nil {
		if !sessions.IsCatalogError(err) {
			return err
		}
		fmt.Fprintf(a.Stderr, "warning: partial session catalog: %s\n", err)
	}
	if a.Output != OutputText {
		return writeStructured(a.Stdout, items, a.Output)
	}
	for _, item := range items {
		fmt.Fprintf(a.Stdout, "%-10s %-36s %5d  %s\n", item.Agent, item.ID, item.MessageCount, item.Title)
	}
	return nil
}

func (a App) sessionInfo(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sm [--json|--yaml] session show <session-id> [--source <agent>] [--peek] [--peek-lines <n>]")
	}
	id := args[0]
	var source string
	peekLines := 0
	for index := 1; index < len(args); index++ {
		switch args[index] {
		case "--source":
			index++
			if index >= len(args) {
				return fmt.Errorf("--source requires a value")
			}
			source = args[index]
		case "--peek":
			peekLines = 5
		case "--peek-lines":
			index++
			if index >= len(args) {
				return fmt.Errorf("--peek-lines requires a value")
			}
			value, err := strconv.Atoi(args[index])
			if err != nil || value < 0 {
				return fmt.Errorf("--peek-lines must be a non-negative integer")
			}
			peekLines = value
		default:
			return fmt.Errorf("unknown session show option %q", args[index])
		}
	}
	detail, err := a.Sessions.Info(id, source)
	if err != nil {
		return err
	}
	if a.Output != OutputText {
		return writeStructured(a.Stdout, detail, a.Output)
	}
	fmt.Fprintf(a.Stdout, "ID: %s\nAgent: %s\n", detail.ID, detail.Provider)
	if detail.Title != "" {
		fmt.Fprintf(a.Stdout, "Title: %s\n", detail.Title)
	}
	if detail.Workspace != "" {
		fmt.Fprintf(a.Stdout, "Workspace: %s\n", detail.Workspace)
	}
	fmt.Fprintf(a.Stdout, "Messages: %d\nUpdated: %s\nSource: %s\n", detail.MessageCount, detail.UpdatedAt, detail.Source)
	if peekLines > len(detail.Messages) {
		peekLines = len(detail.Messages)
	}
	if peekLines > 0 {
		fmt.Fprintln(a.Stdout, "\nTranscript tail:")
		for _, message := range detail.Messages[len(detail.Messages)-peekLines:] {
			fmt.Fprintf(a.Stdout, "[%s] %s\n", message.Role, singleLine(sessions.MessageText(message), 200))
		}
	}
	return nil
}

func (a App) sessionResume(ctx context.Context, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: sm [--json|--yaml] session resume <target-agent> <session-id> [--source <agent>] [--model <model>] [--effort <level>] [--mode <normal|yolo>] [--workspace <path>] [-t|--trim] [--dry-run]")
	}
	agent, err := a.Registry.Get(args[0])
	if err != nil {
		return err
	}
	id := args[1]
	var source string
	request := runtime.RunRequest{}
	trim := false
	dryRun := false
	for index := 2; index < len(args); index++ {
		if handled, err := parseRunOption(args, &index, &request); handled || err != nil {
			if err != nil {
				return err
			}
			continue
		}
		switch args[index] {
		case "--source":
			index++
			if index >= len(args) {
				return fmt.Errorf("--source requires a value")
			}
			source = args[index]
		case "--workspace":
			index++
			if index >= len(args) {
				return fmt.Errorf("--workspace requires a value")
			}
			request.Cwd = args[index]
		case "-t", "--trim":
			trim = true
		case "--dry-run":
			dryRun = true
		default:
			return fmt.Errorf("unknown session resume option %q", args[index])
		}
	}
	detail, err := a.Sessions.Info(id, source)
	if err != nil {
		return err
	}
	return a.resumeSession(ctx, agent, detail, request, trim, dryRun)
}

func (a App) sessionExport(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: sm [--json|--yaml] session export <session-id> [--source <agent>]")
	}
	id := args[0]
	var source string
	for index := 1; index < len(args); index++ {
		switch args[index] {
		case "--source":
			index++
			if index >= len(args) {
				return fmt.Errorf("--source requires a value")
			}
			source = args[index]
		default:
			return fmt.Errorf("unknown session export option %q", args[index])
		}
	}
	detail, err := a.Sessions.Info(id, source)
	if err != nil {
		return err
	}
	return writeStructured(a.Stdout, detail, a.structuredDefault())
}

func (a App) sessionImport(ctx context.Context, args []string) error {
	if len(args) == 0 || len(args) > 2 {
		return fmt.Errorf("usage: sm [--json|--yaml] session import <target-agent> [file]")
	}
	agent, err := a.Registry.Get(args[0])
	if err != nil {
		return err
	}
	path := ""
	if len(args) == 2 {
		path = args[1]
	}
	if err := nativedirs.Ready(agent.ID, true); err != nil {
		return fmt.Errorf("%s blocked: %w", agent.ID, err)
	}
	detail, err := a.readTranscript(path)
	if err != nil {
		return err
	}
	token, err := a.writeResumeSession(ctx, detail, agent.ID, runtime.RunRequest{})
	if err != nil {
		return err
	}
	if a.Output != OutputText {
		return writeStructured(a.Stdout, map[string]string{"agent": agent.ID, "session": token}, a.Output)
	}
	fmt.Fprintf(a.Stdout, "Imported transcript into %s: %s\n", agent.ID, token)
	if agent.ID == "agy" || agent.ID == "claude" || agent.ID == "codex" {
		fmt.Fprintf(a.Stdout, "Resume: sm session resume %s %s\n", agent.ID, token)
	}
	return nil
}

func (a App) readTranscriptBytes(path string) ([]byte, error) {
	if path == "" || path == "-" {
		data, err := io.ReadAll(a.Stdin)
		if err != nil {
			return nil, fmt.Errorf("read stdin: %w", err)
		}
		return data, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read transcript file: %w", err)
	}
	return data, nil
}

func (a App) readTranscript(path string) (sessions.Session, error) {
	data, err := a.readTranscriptBytes(path)
	if err != nil {
		return sessions.Session{}, err
	}
	var detail sessions.Session
	if err := json.Unmarshal(data, &detail); err != nil {
		return sessions.Session{}, fmt.Errorf("parse unified transcript JSON: %w", err)
	}
	return detail, nil
}

func (a App) readProtocolTranscript(path string) (sessions.ProtocolSession, error) {
	data, err := a.readTranscriptBytes(path)
	if err != nil {
		return sessions.ProtocolSession{}, err
	}
	return parseContinueProtocolSession(data)
}

func parseContinueProtocolSession(data []byte) (sessions.ProtocolSession, error) {
	detail, err := transcript.ParseSession(data)
	if err == nil {
		return detail, nil
	}
	// Legacy v1 callers (e.g. Harness wake inputs) may omit top-level id/provider.
	var v1 sessions.Session
	if json.Unmarshal(data, &v1) == nil && len(v1.Messages) > 0 {
		if v1.ID == "" {
			v1.ID = "continue"
		}
		if v1.Provider == "" {
			v1.Provider = "harness"
		}
		if upgraded, upErr := sessions.ToProtocolSession(v1); upErr == nil {
			return upgraded, nil
		}
	}
	return sessions.ProtocolSession{}, fmt.Errorf("parse unified transcript: %w", err)
}

func (a App) resumeTranscriptFile(ctx context.Context, path string) error {
	detail, err := a.readTranscript(path)
	if err != nil {
		return err
	}
	// Exported transcripts may come from another machine; an inaccessible
	// workspace must not block resume, so fall back to the current directory.
	if detail.Workspace != "" {
		if info, err := os.Stat(detail.Workspace); err != nil || !info.IsDir() {
			detail.Workspace = ""
		}
	}
	reader := bufio.NewReader(a.Stdin)
	return a.resumeSessionInteractive(ctx, reader, detail, false)
}

func transcriptFileName(detail sessions.Session) string {
	mapped := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return '-'
	}, detail.Title)
	mapped = strings.Trim(strings.Join(strings.FieldsFunc(mapped, func(r rune) bool { return r == '-' }), "-"), "-")
	if runes := []rune(mapped); len(runes) > 40 {
		mapped = string(runes[:40])
	}
	id := detail.ID
	if runes := []rune(id); len(runes) > 8 {
		id = string(runes[:8])
	}
	parts := []string{detail.Provider}
	if mapped != "" {
		parts = append(parts, mapped)
	}
	if id != "" {
		parts = append(parts, id)
	}
	return strings.Join(parts, "-") + ".json"
}

func (a App) resumeSession(ctx context.Context, agent runtime.Agent, detail sessions.Session, request runtime.RunRequest, fresh, dryRun bool) error {
	detail, restored, err := loadSessionHistory(detail)
	if err != nil {
		return err
	}
	return a.resumePreparedSession(ctx, agent, detail, request, fresh, dryRun, restored)
}

func (a App) resumePreparedSession(ctx context.Context, agent runtime.Agent, detail sessions.Session, request runtime.RunRequest, fresh, dryRun, forceImport bool) error {
	var err error
	workspace := request.Cwd
	if workspace == "" {
		workspace = detail.Workspace
	}
	if workspace == "" {
		workspace, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("read working directory: %w", err)
		}
	}
	workspace, err = filepath.Abs(workspace)
	if err != nil {
		return fmt.Errorf("resolve workspace: %w", err)
	}
	info, err := os.Stat(workspace)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("session workspace %s is not an accessible directory", workspace)
	}
	request.Cwd = workspace
	var ad *nativedirs.AgentDirs
	if agent.ID == "agy" {
		ad, err = nativedirs.ResolveAgyLaunch(nativedirs.FromEnv(), request, agentparams.Interactive)
		if err != nil {
			return err
		}
		request.MCP = ad.MCP
	}
	if _, err := agentparams.Build(agent.ID, agentparams.Interactive, request); err != nil {
		return err
	}
	if err := a.rejectStructuredNative("session resume", dryRun); err != nil {
		return err
	}
	if fresh {
		if dryRun {
			if count := freshOffloadTurnCount(detail.Messages); count > 0 {
				fmt.Fprintf(a.Stderr, "dry run: would offload %d turns to %s\n", count, offloadHistoryDir(a.Sessions.HomeDir))
			}
		} else if detail, err = a.freshSessionDetail(detail); err != nil {
			return err
		}
	}
	var resumeToken string
	// Edited transcripts must be imported even when resuming with the same agent.
	if detail.Provider == agent.ID && !fresh && !forceImport {
		resumeToken = detail.ID
	} else {
		detail.Workspace = workspace
		if agent.ID == "pi" {
			detail, request.SystemPrompt = sessions.PreparePiTranscript(detail, request.SystemPrompt)
		}
		if dryRun {
			// The Codex provider read would launch codex against an unprepared
			// CODEX_HOME, so a dry run only plans the path.
			var path string
			resumeToken, path, err = sessions.PlanSessionFile(detail, agent.ID, resumeStateDir(a.Sessions.HomeDir), a.Sessions.HomeDir)
			if err != nil {
				return fmt.Errorf("plan resume session: %w", err)
			}
			fmt.Fprintf(a.Stderr, "dry run: would write resume session %s\n", path)
		} else if resumeToken, err = a.writeResumeSession(ctx, detail, agent.ID, request); err != nil {
			return fmt.Errorf("prepare resume session: %w", err)
		}
	}
	request.Cwd, request.Session = workspace, resumeToken
	if err := injectBuiltinMCP(agent.ID, &request); err != nil {
		return err
	}
	var plan runtime.CommandPlan
	if ad != nil {
		plan, err = drivers.PlanWithDirs(agent.ID, agentparams.Interactive, request, ad)
	} else {
		plan, err = agent.Launch.PlanRun(request)
	}
	if err == nil {
		prepareAgyNativePlan(agent.ID, &plan)
	}
	if err != nil {
		return err
	}
	if dryRun {
		return writeStructured(a.Stdout, plan, a.structuredDefault())
	}
	if _, err := a.agentPath(ctx, agent.Binary); err != nil {
		return fmt.Errorf("locate %s: %w", agent.Name, err)
	}
	result, err := a.executeTrackedSession(ctx, plan, runtime.ExecuteOptions{Interactive: true, Stdin: a.Stdin, Stdout: a.Stdout, Stderr: a.Stderr}, resumeToken)
	if err != nil {
		return &ExitError{Code: result.ExitCode, Err: err}
	}
	return nil
}

func (a App) chooseModel(ctx context.Context, reader *bufio.Reader, agent runtime.Agent) (string, error) {
	if !hasCapability(agent.Capabilities, runtime.CapabilityModelList) {
		_, err := a.chooseOptions(reader, "Choose a model:", []string{"Native default"})
		return "", err
	}
	models, err := agent.Models.ListModels(ctx, a.Runner)
	if err != nil {
		return "", err
	}
	if len(models) == 0 {
		return "", fmt.Errorf("%s returned no models", agent.Name)
	}
	labels := make([]string, len(models)+1)
	labels[0] = "Native default"
	for index, model := range models {
		labels[index+1] = model.ID
		if model.DisplayName != "" && model.DisplayName != model.ID {
			labels[index+1] += "  " + model.DisplayName
		}
	}
	choice, err := a.chooseOptions(reader, "Choose a model:", labels)
	if err != nil {
		return "", err
	}
	if choice == 0 {
		return "", nil
	}
	return models[choice-1].ID, nil
}

func (a App) prompt(reader *bufio.Reader, label string, allowBlank bool) (string, error) {
	fmt.Fprint(a.Stdout, label)
	value, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read interactive input: %w", err)
	}
	if errors.Is(err, io.EOF) && value == "" {
		return "", errors.New("interactive input closed")
	}
	value = strings.TrimSpace(value)
	if value == "" && !allowBlank {
		return "", errors.New("a selection is required")
	}
	return value, nil
}

func sessionUsageError() error {
	return fmt.Errorf("usage: sm [--json|--yaml] session <list|show|resume|export|import|continue> [args...]")
}

func singleLine(value string, max int) string {
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max-1]) + "…"
}

func (a App) printHelp() {
	fmt.Fprint(a.Stdout, `SessionMan — The translator between your favorite coding agents.

USAGE
  sm [--session-dir <path>] [--config-dir <path>] [--include-subagents]
  sm --resume <transcript-file>
  sm <agent> [options] [-- <native args...>]
  sm [--json|--yaml] <command> [args...]

COMMON WORKFLOWS
  Load a session in another agent when usage runs out
    sm → select a session → Enter → choose an agent

  Trim a bloated session and continue seamlessly
    sm → select a session → t → choose an agent

  Find an old session across all your agents and get back to work
    sm session list --all --limit 20

  Ship a session so someone else can pick up where you left off
    sm → select a session → e
    Recipient: sm --resume <exported-file>

COMMANDS
  sm last [-m|--manual|-t|--trim]         Resume the most recently closed session
  sm session <list|show|resume|export|import|continue> [args...]
  sm agent <list|show|install|updates|update|run|exec> [args...]
    sm agent updates <agent> [--install-root <dir>]
    sm agent update <agent> --install-root <dir>
  sm preset <list|show> [args...]
  sm auth <list|show|usage|login|logout> [args...]
  sm skill <list|show|install> [args...]
  sm hook list
  sm mcp <list|show|serve> [args...]
  sm [--json|--yaml] status [--usage]    Show runtime status (optionally with usage)
  sm [--json|--yaml] usage [agent]       Show subscription usage
  sm wait <agent-id> --after <seq>
  sm update                  Update SessionMan to the latest release
  sm version                 Show version

  Non-interactive execution:
    sm agent exec <agy|claude|codex|pi> [--model <model>] [--resume <session-id>] [--cwd <path>] [--dry-run] < prompt.txt
    sm --json session continue <agy|claude|codex|pi> [--stream] [--duplex] [--model <model>] [--append-system-prompt <text>] [--mcp-config <file>] [--mode yolo] < transcript.json
    agy emits stream events after the turn and wraps the appended system prompt in <system-prompt> tags in the user message; pi requires --model <provider/model>.

AGENT OPTIONS
  --model <model>             Select a model
  --effort <level>            Set reasoning effort
  --mode <normal|yolo>        Select execution mode
  --user-config <true|false>  Control loading of user configuration
  --minimum                   Run with minimal built-in tools while keeping explicit skills and MCP
  --cwd <path>               Set the working directory
  --dry-run                  Show the invocation without launching
  -- <native args...>        Pass arguments to the native agent

OUTPUT & DIAGNOSTICS
  --json | --yaml            Structured command output
  --verbose                  Log raw external I/O and errors as JSON on stderr
  SM_LOG=debug               Enable the same diagnostic logging

SUPPORTED AGENTS
  agy · claude · codex · dsh · pi

DIRECTORY ISOLATION
`+nativedirs.HelpText()+"\n")
}

func (a App) printSessionHelp() {
	fmt.Fprintf(a.Stdout, "%s\n  sm [--json|--yaml] session resume <target-agent> <session-id> [--source <agent>] [--model <model>] [--effort <level>] [--mode <normal|yolo>] [--workspace <path>] [-t|--trim] [--dry-run]\n\nDIRECTORY ISOLATION\n%s\n", sessionUsageError(), nativedirs.HelpText())
}

var convertProviders = []string{"agy", "claude", "codex", "pi"}

func isConvertProvider(id string) bool {
	for _, p := range convertProviders {
		if p == id {
			return true
		}
	}
	return false
}

func (a App) convert(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: sm [--json|--yaml] convert <to|from> <provider>")
	}
	switch args[0] {
	case "to":
		return a.convertTo(args[1])
	case "from":
		return a.convertFrom(args[1])
	default:
		return fmt.Errorf("usage: sm [--json|--yaml] convert <to|from> <provider>")
	}
}

func (a App) convertTo(provider string) error {
	if !isConvertProvider(provider) {
		return fmt.Errorf("unknown convert provider %q; supported: %s", provider, strings.Join(convertProviders, ", "))
	}
	data, err := io.ReadAll(a.Stdin)
	if err != nil {
		return fmt.Errorf("read stdin: %w", err)
	}
	ps, err := parseContinueProtocolSession(data)
	if err == nil {
		switch provider {
		case "agy":
			return a.convertToAgyProtocol(ps)
		case "claude":
			return writeJSONL(a.Stdout, sessions.SerializeClaudeProtocol(ps))
		case "codex":
			return writeJSONL(a.Stdout, sessions.SerializeCodexProtocol(ps))
		case "pi":
			return writeJSONL(a.Stdout, sessions.SerializePiProtocol(ps))
		}
	}
	var detail sessions.Session
	if err := json.Unmarshal(data, &detail); err != nil {
		return fmt.Errorf("parse unified JSON from stdin: %w", err)
	}

	switch provider {
	case "agy":
		return a.convertToAgy(detail)
	case "claude":
		return writeJSONL(a.Stdout, sessions.SerializeClaude(detail))
	case "codex":
		return writeJSONL(a.Stdout, sessions.SerializeCodex(detail))
	case "pi":
		return writeJSONL(a.Stdout, sessions.SerializePi(detail))
	}
	return nil
}

func (a App) convertFrom(provider string) error {
	if !isConvertProvider(provider) {
		return fmt.Errorf("unknown convert provider %q; supported: %s", provider, strings.Join(convertProviders, ", "))
	}
	data, err := io.ReadAll(a.Stdin)
	if err != nil {
		return fmt.Errorf("read stdin: %w", err)
	}

	if provider == "agy" {
		return a.convertFromAgy(data)
	}
	var records []map[string]any
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			return fmt.Errorf("parse %s JSONL from stdin: %w", provider, err)
		}
		records = append(records, record)
	}

	detail, ok := sessions.ParseRecords(provider, records)
	if !ok {
		return fmt.Errorf("no valid session found in %s input", provider)
	}

	output := a.Output
	if output == OutputText {
		output = OutputJSON
	}
	return writeStructured(a.Stdout, detail, output)
}

func writeJSONL(writer io.Writer, records []map[string]any) error {
	encoder := json.NewEncoder(writer)
	for _, record := range records {
		if err := encoder.Encode(record); err != nil {
			return err
		}
	}
	return nil
}

type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string { return e.Err.Error() }
func (e *ExitError) Unwrap() error { return e.Err }

func ExitCode(err error) int {
	var exitErr *ExitError
	if errors.As(err, &exitErr) && exitErr.Code > 0 {
		return exitErr.Code
	}
	return 1
}

func parseOutputFormat(args []string) (OutputFormat, []string, error) {
	format := OutputText
	for len(args) > 0 {
		var selected OutputFormat
		switch args[0] {
		case "--json":
			selected = OutputJSON
		case "--yaml":
			selected = OutputYAML
		default:
			return format, args, nil
		}
		if format != OutputText && format != selected {
			return OutputText, nil, fmt.Errorf("--json and --yaml are mutually exclusive")
		}
		format = selected
		args = args[1:]
	}
	return format, args, nil
}

func writeStructured(writer io.Writer, value any, format OutputFormat) error {
	switch format {
	case OutputJSON:
		encoder := json.NewEncoder(writer)
		encoder.SetIndent("", "  ")
		return encoder.Encode(value)
	case OutputYAML:
		var buf bytes.Buffer
		encoder := yaml.NewEncoder(&buf)
		encoder.SetIndent(2)
		if err := encoder.Encode(value); err != nil {
			_ = encoder.Close()
			return err
		}
		if err := encoder.Close(); err != nil {
			return err
		}
		_, err := writer.Write(repairYAMLBlockScalarTabs(buf.Bytes()))
		return err
	default:
		return fmt.Errorf("unsupported structured output format %q", format)
	}
}

func (a App) rejectStructured(operation string) error {
	if a.Output == OutputText {
		return nil
	}
	return fmt.Errorf("--%s is not supported for %s", a.Output, operation)
}

func (a App) rejectStructuredNative(operation string, dryRun bool) error {
	if dryRun || a.Output == OutputText {
		return nil
	}
	return fmt.Errorf("--%s is only supported for %s with --dry-run because native output is passed through", a.Output, operation)
}

type errorEnvelope struct {
	Error structuredError `json:"error" yaml:"error"`
}

type structuredError struct {
	Code     string `json:"code" yaml:"code"`
	Message  string `json:"message" yaml:"message"`
	ExitCode int    `json:"exit_code" yaml:"exit_code"`
}

func WriteError(writer io.Writer, args []string, err error) error {
	format, _, formatErr := parseOutputFormat(args)
	if formatErr != nil || format == OutputText {
		_, writeErr := fmt.Fprintf(writer, "sm: %v\n", err)
		return writeErr
	}
	envelope := errorEnvelope{Error: structuredError{
		Code: classifyError(err), Message: err.Error(), ExitCode: ExitCode(err),
	}}
	return writeStructured(writer, envelope, format)
}

func classifyError(err error) string {
	var exitErr *ExitError
	if errors.As(err, &exitErr) {
		return "external_command"
	}
	message := err.Error()
	if strings.Contains(message, "no verified") || strings.Contains(message, "does not expose a verified") {
		return "unsupported_capability"
	}
	for _, marker := range []string{"usage:", "unknown command", "unknown ", "requires a value", "must be", "mutually exclusive", "is only supported"} {
		if strings.Contains(message, marker) {
			return "usage"
		}
	}
	return "operation_failed"
}

func (a App) structuredDefault() OutputFormat {
	if a.Output == OutputText {
		return OutputJSON
	}
	return a.Output
}

func firstLine(value string) string {
	value = strings.TrimSpace(value)
	if line, _, ok := strings.Cut(value, "\n"); ok {
		return strings.TrimSpace(line)
	}
	return value
}
