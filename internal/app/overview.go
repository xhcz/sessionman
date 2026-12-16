package app

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/xhcz/sessionman/internal/drivers"
	"github.com/xhcz/sessionman/internal/runtime"
)

const overviewTimeout = 18 * time.Second

type overviewStatus string

const (
	overviewReady        overviewStatus = "ready"
	overviewNotInstalled overviewStatus = "not_installed"
	overviewNotLoggedIn  overviewStatus = "not_logged_in"
	overviewUnknown      overviewStatus = "unknown"
)

type modelStatus string

const (
	modelsAvailable modelStatus = "available"
	modelsNone      modelStatus = "none_available"
	modelsUnknown   modelStatus = "unknown"
)

type overviewResult struct {
	Agents []agentOverview `json:"agents" yaml:"agents"`
}

type agentOverview struct {
	Warning    string                 `json:"warning,omitempty" yaml:"warning,omitempty"`
	ID         string                 `json:"id" yaml:"id"`
	Name       string                 `json:"name" yaml:"name"`
	Status     overviewStatus         `json:"status" yaml:"status"`
	Error      string                 `json:"error,omitempty" yaml:"error,omitempty"`
	Path       string                 `json:"path,omitempty" yaml:"path,omitempty"`
	Version    string                 `json:"version,omitempty" yaml:"version,omitempty"`
	Auth       string                 `json:"auth,omitempty" yaml:"auth,omitempty"`
	ErrorStage string                 `json:"error_stage,omitempty" yaml:"error_stage,omitempty"`
	Accounts   []runtime.AuthProvider `json:"accounts,omitempty" yaml:"accounts,omitempty"`
	Models     *modelsOverview        `json:"models,omitempty" yaml:"models,omitempty"`
	Usage      *usageEntry            `json:"usage,omitempty" yaml:"usage,omitempty"`
}

type modelsOverview struct {
	Status modelStatus     `json:"status" yaml:"status"`
	Error  string          `json:"error,omitempty" yaml:"error,omitempty"`
	Items  []overviewModel `json:"items,omitempty" yaml:"items,omitempty"`
}

type overviewModel struct {
	ID          string `json:"id" yaml:"id"`
	DisplayName string `json:"display_name,omitempty" yaml:"display_name,omitempty"`
}

func (a App) overview(ctx context.Context, args []string) error {
	includeUsage := false
	for _, arg := range args {
		if arg == "--usage" {
			includeUsage = true
			continue
		}
		return fmt.Errorf("usage: sm [--json|--yaml] status [--usage]")
	}
	result := a.collectOverview(ctx, includeUsage, overviewTimeout)
	if a.Output != OutputText {
		return writeStructured(a.Stdout, result, a.Output)
	}
	return writeOverviewTree(a.Stdout, result, a.Color)
}

func (a App) collectOverview(ctx context.Context, includeUsage bool, timeout time.Duration) overviewResult {
	agents := a.Registry.All()
	result := overviewResult{Agents: make([]agentOverview, len(agents))}
	var wg sync.WaitGroup
	for i, agent := range agents {
		wg.Add(1)
		go func(idx int, ag runtime.Agent) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			detection := a.detectAgent(ctx, ag)
			item := a.queryAgentOverview(ctx, ag, detection)
			if includeUsage && item.Auth == "logged_in" && hasCapability(ag.Capabilities, runtime.CapabilityUsage) && ag.Usage != nil {
				entry := a.queryAgentUsageEntry(ctx, ag)
				item.Usage = &entry
			}
			result.Agents[idx] = item
		}(i, agent)
	}
	wg.Wait()
	return result
}

func (a App) detectAgent(ctx context.Context, agent runtime.Agent) runtime.Detection {
	candidate, err := a.resolveAgent(ctx, agent.Binary)
	detection := runtime.Detection{
		ID: agent.ID, Name: agent.Name, Capabilities: agent.Capabilities, Icon: drivers.Icon(agent),
		Path: candidate.Path, Version: firstLine(candidate.Version), Installed: candidate.Path != "",
		Warning: runtime.RedactSecrets(candidate.Warning),
	}
	if err != nil && detection.Installed {
		detection.Error = runtime.RedactSecrets(err.Error())
	}
	return detection
}

func (a App) queryAgentOverview(ctx context.Context, agent runtime.Agent, detection runtime.Detection) agentOverview {
	item := agentOverview{ID: detection.ID, Name: detection.Name, Warning: detection.Warning, Path: detection.Path, Version: detection.Version}
	if !detection.Installed {
		item.Status = overviewNotInstalled
		return item
	}
	if detection.Error != "" {
		item.Status = overviewUnknown
		item.ErrorStage = "version"
		item.Error = detection.Error
		return item
	}
	if !hasCapability(agent.Capabilities, runtime.CapabilityAuthStatus) {
		item.Status = overviewUnknown
		return item
	}
	status, err := agent.Auth.Status(ctx, a.Runner)
	if err != nil {
		item.Status = overviewUnknown
		item.Auth = "unknown"
		item.ErrorStage = "auth"
		item.Error = runtime.RedactSecrets(err.Error())
		return item
	}
	if len(status.Providers) == 0 {
		item.Auth = "not_logged_in"
		item.Status = overviewNotLoggedIn
		return item
	}
	item.Auth = "logged_in"
	item.Status = overviewReady
	item.Accounts = status.Providers
	item.Models = a.queryModels(ctx, agent)
	if hasCapability(agent.Capabilities, runtime.CapabilityModelList) && item.Models.Status != modelsAvailable {
		item.Status = overviewUnknown
		item.ErrorStage = "models"
		item.Error = item.Models.Error
		if item.Error == "" {
			item.Error = "no models available"
		}
	}
	return item
}

func (a App) queryModels(ctx context.Context, agent runtime.Agent) *modelsOverview {
	if !hasCapability(agent.Capabilities, runtime.CapabilityModelList) {
		return &modelsOverview{Status: modelsUnknown}
	}
	models, err := agent.Models.ListModels(ctx, a.Runner)
	if err != nil {
		return &modelsOverview{Status: modelsUnknown, Error: runtime.RedactSecrets(err.Error())}
	}
	if len(models) == 0 {
		return &modelsOverview{Status: modelsNone}
	}
	items := make([]overviewModel, 0, len(models))
	for _, model := range models {
		items = append(items, overviewModel{ID: model.ID, DisplayName: model.DisplayName})
	}
	return &modelsOverview{Status: modelsAvailable, Items: items}
}

func hasCapability(capabilities []runtime.Capability, expected runtime.Capability) bool {
	for _, capability := range capabilities {
		if capability == expected {
			return true
		}
	}
	return false
}

func writeOverviewTree(writer io.Writer, result overviewResult, color bool) error {
	if _, err := fmt.Fprintln(writer, colorize(color, ansiBold, "agents")); err != nil {
		return err
	}
	for index, item := range result.Agents {
		lastAgent := index == len(result.Agents)-1
		branch, continuation := "├──", "│   "
		if lastAgent {
			branch, continuation = "└──", "    "
		}
		label := item.ID
		if item.Status == overviewReady {
			label = colorize(color, ansiGreen, label)
		} else {
			label += " " + formatOverviewStatus(item.Status, color)
		}
		if _, err := fmt.Fprintf(writer, "%s %s\n", colorize(color, ansiDim, branch), label); err != nil {
			return err
		}
		if item.Error != "" {
			if _, err := fmt.Fprintf(writer, "%s%s: %s\n", continuation, item.ErrorStage, item.Error); err != nil {
				return err
			}
		}
		if item.Auth != "logged_in" {
			continue
		}
		if err := writeAccountsTree(writer, continuation, item.Accounts, color); err != nil {
			return err
		}
		if err := writeModelsTree(writer, continuation, item.Models, item.Usage == nil, color); err != nil {
			return err
		}
		if item.Usage != nil {
			if err := writeUsageTree(writer, continuation, item.Usage, color); err != nil {
				return err
			}
		}
	}
	return nil
}

func formatOverviewStatus(status overviewStatus, color bool) string {
	switch status {
	case overviewNotInstalled:
		return colorize(color, ansiDim, "(not installed)")
	case overviewNotLoggedIn:
		return colorize(color, ansiYellow, "(not logged in)")
	case overviewUnknown:
		return colorize(color, ansiRed, "(status unknown)")
	default:
		return ""
	}
}

func writeAccountsTree(writer io.Writer, prefix string, accounts []runtime.AuthProvider, color bool) error {
	branch := colorize(color, ansiDim, prefix+"├──")
	if len(accounts) == 1 {
		_, err := fmt.Fprintf(writer, "%s account: %s\n", branch, colorize(color, ansiCyan, formatAccount(accounts[0])))
		return err
	}
	if _, err := fmt.Fprintf(writer, "%s accounts\n", branch); err != nil {
		return err
	}
	for index, account := range accounts {
		accountBranch := "├──"
		if index == len(accounts)-1 {
			accountBranch = "└──"
		}
		if _, err := fmt.Fprintf(writer, "%s %s\n", colorize(color, ansiDim, prefix+"│   "+accountBranch), colorize(color, ansiCyan, formatAccount(account))); err != nil {
			return err
		}
	}
	return nil
}

func formatAccount(account runtime.AuthProvider) string {
	details := make([]string, 0, 2)
	if account.Method != "" {
		details = append(details, account.Method)
	}
	if account.Subscription != "" {
		details = append(details, account.Subscription)
	}
	if len(details) == 0 {
		return account.ID
	}
	return account.ID + " (" + strings.Join(details, ", ") + ")"
}

func writeModelsTree(writer io.Writer, prefix string, models *modelsOverview, isLast bool, color bool) error {
	branchChar := "├──"
	childPrefix := prefix + "│   "
	if isLast {
		branchChar = "└──"
		childPrefix = prefix + "    "
	}
	branch := colorize(color, ansiDim, prefix+branchChar)
	if models == nil || models.Status == modelsUnknown {
		_, err := fmt.Fprintf(writer, "%s models %s\n", branch, colorize(color, ansiRed, "(status unknown)"))
		return err
	}
	if models.Status == modelsNone {
		_, err := fmt.Fprintf(writer, "%s models %s\n", branch, colorize(color, ansiYellow, "(none available)"))
		return err
	}
	if _, err := fmt.Fprintf(writer, "%s models\n", branch); err != nil {
		return err
	}
	for index, model := range models.Items {
		modelBranch := "├──"
		if index == len(models.Items)-1 {
			modelBranch = "└──"
		}
		label := model.ID
		if model.DisplayName != "" && model.DisplayName != model.ID {
			label += " — " + model.DisplayName
		}
		if _, err := fmt.Fprintf(writer, "%s %s\n", colorize(color, ansiDim, childPrefix+modelBranch), colorize(color, ansiCyan, label)); err != nil {
			return err
		}
	}
	return nil
}

func writeUsageTree(writer io.Writer, prefix string, usage *usageEntry, color bool) error {
	branch := colorize(color, ansiDim, prefix+"└──")
	if usage.Status == "error" {
		_, err := fmt.Fprintf(writer, "%s usage %s\n", branch, colorize(color, ansiRed, "(error: "+usage.Error+")"))
		return err
	}
	if _, err := fmt.Fprintf(writer, "%s usage\n", branch); err != nil {
		return err
	}
	var lines []string
	for _, g := range usage.Groups {
		for _, w := range g.Windows {
			name := w.Name
			if len(usage.Groups) > 1 {
				name = g.Name + " · " + name
			}
			wCopy := w
			wCopy.Name = name
			lines = append(lines, formatUsageWindowLine(wCopy, color))
		}
	}
	if usage.Note != "" {
		lines = append(lines, usage.Note)
	}
	if usage.ResetCredits != nil {
		lines = append(lines, fmt.Sprintf("reset credits: %d available", *usage.ResetCredits))
	}
	for idx, line := range lines {
		leafBranch := "├──"
		if idx == len(lines)-1 {
			leafBranch = "└──"
		}
		if _, err := fmt.Fprintf(writer, "%s %s\n", colorize(color, ansiDim, prefix+"    "+leafBranch), line); err != nil {
			return err
		}
	}
	return nil
}
