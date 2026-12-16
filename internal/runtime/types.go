package runtime

import (
	"context"
	"encoding/json"
	"io"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/nativedirs"
)

type Capability string

const (
	CapabilityLaunch      Capability = "launch"
	CapabilityAuthLogin   Capability = "auth_login"
	CapabilityAuthStatus  Capability = "auth_status"
	CapabilityAuthLogout  Capability = "auth_logout"
	CapabilityModelList   Capability = "model_list"
	CapabilityModelSelect Capability = "model_select"
	CapabilityUsage       Capability = "usage"
	CapabilityExec        Capability = "exec"
	// CapabilityRoute marks agents that serve as a Harness route:
	// `sm session continue <agent> --stream` with --model/--effort/--mode.
	CapabilityRoute Capability = "route"
)

type CommandPlan struct {
	NativeDirs *nativedirs.AgentDirs `json:"-" yaml:"-"`
	ClaudeMCP  []byte                `json:"-" yaml:"-"`
	Executable string                `json:"executable" yaml:"executable"`
	Args       []string              `json:"args" yaml:"args"`
	Cwd        string                `json:"cwd,omitempty" yaml:"cwd,omitempty"`
	Env        map[string]string     `json:"env,omitempty" yaml:"env,omitempty"`
	UnsetEnv   []string              `json:"unset_env,omitempty" yaml:"unset_env,omitempty"`
	// Agent triggers nativedirs.Ready + ResolvedArgs before process start.
	Agent string `json:"-" yaml:"-"`
	// OwnProcessTree enrolls native execution and its tools in a Windows kill-on-close job.
	OwnProcessTree bool `json:"-" yaml:"-"`
}

type Detection struct {
	Warning      string       `json:"warning,omitempty" yaml:"warning,omitempty"`
	Error        string       `json:"error,omitempty" yaml:"error,omitempty"`
	ID           string       `json:"id" yaml:"id"`
	Name         string       `json:"name" yaml:"name"`
	Installed    bool         `json:"installed" yaml:"installed"`
	Path         string       `json:"path,omitempty" yaml:"path,omitempty"`
	Version      string       `json:"version,omitempty" yaml:"version,omitempty"`
	Capabilities []Capability `json:"capabilities" yaml:"capabilities"`
	Icon         string       `json:"icon" yaml:"icon"`
}

type Model struct {
	ID          string `json:"id" yaml:"id"`
	DisplayName string `json:"display_name,omitempty" yaml:"display_name,omitempty"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	Source      string `json:"source" yaml:"source"`
	// Efforts is set only when the source lists supported reasoning levels for this model.
	Efforts       []string `json:"efforts,omitempty" yaml:"efforts,omitempty"`
	DefaultEffort string   `json:"default_effort,omitempty" yaml:"default_effort,omitempty"`
	Recommended   bool     `json:"recommended,omitempty" yaml:"recommended,omitempty"`
}

type RunRequest = agentparams.Request

type ExecuteOptions struct {
	Interactive        bool
	CancelProcessGroup bool
	SkipNativeDirs     bool
	Stdin              io.Reader
	Stdout             io.Writer
	Stderr             io.Writer
}

type CommandResult struct {
	Stdout   string `json:"stdout" yaml:"stdout"`
	Stderr   string `json:"stderr" yaml:"stderr"`
	ExitCode int    `json:"exit_code" yaml:"exit_code"`
}

type AuthPlan struct {
	Command     CommandPlan `json:"command" yaml:"command"`
	Instruction string      `json:"instruction,omitempty" yaml:"instruction,omitempty"`
}

type AuthStatus struct {
	Agent     string         `json:"agent" yaml:"agent"`
	Supported bool           `json:"supported" yaml:"supported"`
	Providers []AuthProvider `json:"providers" yaml:"providers"`
}

type AuthProvider struct {
	ID           string `json:"id" yaml:"id"`
	Method       string `json:"method,omitempty" yaml:"method,omitempty"`
	Subscription string `json:"subscription,omitempty" yaml:"subscription,omitempty"`
}

type Runner interface {
	Execute(context.Context, CommandPlan, ExecuteOptions) (CommandResult, error)
}

type JSONRPCRunner interface {
	ExecuteJSONRPC(context.Context, CommandPlan, []json.RawMessage, json.RawMessage) (json.RawMessage, error)
}

type ClaudeControlRunner interface {
	ExecuteClaudeControl(context.Context, CommandPlan, json.RawMessage, string) (json.RawMessage, error)
}

type LaunchDriver interface {
	PlanRun(RunRequest) (CommandPlan, error)
}

type PackageDriver interface {
	PlanInstall(version string) (CommandPlan, error)
}

type ModelDriver interface {
	ListModels(context.Context, Runner) ([]Model, error)
}

type AuthDriver interface {
	PlanLogin() AuthPlan
	PlanLogout() AuthPlan
	SupportsStatus() bool
	SupportsLogout() bool
	Status(context.Context, Runner) (AuthStatus, error)
}

type UsageWindow struct {
	Disabled         bool     `json:"disabled,omitempty" yaml:"disabled,omitempty"`
	ID               string   `json:"id,omitempty" yaml:"id,omitempty"`
	Name             string   `json:"name" yaml:"name"`
	Window           string   `json:"window,omitempty" yaml:"window,omitempty"`
	UsedPercent      *float64 `json:"used_percent,omitempty" yaml:"used_percent,omitempty"`
	RemainingPercent *float64 `json:"remaining_percent,omitempty" yaml:"remaining_percent,omitempty"`
	UsedAmount       *float64 `json:"used_amount,omitempty" yaml:"used_amount,omitempty"`
	RemainingAmount  *float64 `json:"remaining_amount,omitempty" yaml:"remaining_amount,omitempty"`
	LimitAmount      *float64 `json:"limit_amount,omitempty" yaml:"limit_amount,omitempty"`
	Unit             string   `json:"unit,omitempty" yaml:"unit,omitempty"`
	Unlimited        bool     `json:"unlimited,omitempty" yaml:"unlimited,omitempty"`
	ResetsAt         string   `json:"resets_at,omitempty" yaml:"resets_at,omitempty"`
}

type UsageGroup struct {
	Name    string        `json:"name" yaml:"name"`
	Windows []UsageWindow `json:"windows" yaml:"windows"`
}

type UsageReport struct {
	Agent        string       `json:"agent" yaml:"agent"`
	Supported    bool         `json:"supported" yaml:"supported"`
	Subscription string       `json:"subscription,omitempty" yaml:"subscription,omitempty"`
	Groups       []UsageGroup `json:"groups,omitempty" yaml:"groups,omitempty"`
	ResetCredits *int         `json:"reset_credits,omitempty" yaml:"reset_credits,omitempty"`
	Note         string       `json:"note,omitempty" yaml:"note,omitempty"`
}

type UsageDriver interface {
	Usage(context.Context, Runner) (UsageReport, error)
}

type Agent struct {
	ID           string
	Name         string
	Binary       string
	Launch       LaunchDriver
	Models       ModelDriver
	Auth         AuthDriver
	Usage        UsageDriver
	Install      PackageDriver
	Capabilities []Capability
	// Color is an xterm-256 index shared by the TUI and the icon badge.
	Color int
}
