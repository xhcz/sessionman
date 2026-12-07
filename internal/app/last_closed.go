package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xhcz/sessionman/internal/hooks"
	"github.com/xhcz/sessionman/internal/runtime"
	"github.com/xhcz/sessionman/internal/subagents"
)

const (
	sessionReportEnv = hooks.SessionReportEnv
)

var outerOwnerOnce sync.Once
var outerOwnerID string
var reloadActionActive atomic.Bool

func ensureOuterOwner() string {
	outerOwnerOnce.Do(func() {
		var id [16]byte
		if _, err := rand.Read(id[:]); err == nil {
			outerOwnerID = fmt.Sprintf("outer-%x", id[:])
		} else {
			outerOwnerID = fmt.Sprintf("outer-%d-%d", os.Getpid(), time.Now().UnixNano())
		}
	})
	return outerOwnerID
}

func (a App) executeTrackedSession(ctx context.Context, plan runtime.CommandPlan, options runtime.ExecuteOptions, sessionID string) (runtime.CommandResult, error) {
	switch plan.Agent {
	case "agy", "claude", "codex", "pi":
	default:
		return a.Runner.Execute(ctx, plan, options)
	}
	sessionID = resumeSessionID(plan.Agent, sessionID)
	if options.Interactive && os.Getenv("SM_HOST_AGENT_DIR") == "" {
		plan.Env = withPlanEnv(plan.Env, "SM_OUTER_OWNER_ID", ensureOuterOwner())
		plan.Env = withPlanEnv(plan.Env, "SM_OUTER_OWNER_PID", fmt.Sprint(os.Getpid()))
	}
	dir, err := os.MkdirTemp("", "sessionman-session-")
	if err != nil {
		a.logSessionTrackingError(err)
		return a.Runner.Execute(ctx, plan, options)
	}
	defer os.RemoveAll(dir)
	report := filepath.Join(dir, "session-id")
	if observed, err := observeSession(plan, report); err == nil {
		plan = observed
	} else {
		a.logSessionTrackingError(err)
	}
	if options.Interactive {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt)
		defer signal.Stop(sigCh)
	}
	result, runErr := a.Runner.Execute(ctx, plan, options)
	closedAt := time.Now()
	initialID := sessionID
	sessionID = ""
	if candidates, ok, err := readReportedSessionIDs(report); err != nil {
		a.logSessionTrackingError(err)
	} else if ok {
		for i := len(candidates) - 1; i >= 0; i-- {
			if a.Sessions.HasTopLevelSession(plan.Agent, candidates[i]) {
				sessionID = candidates[i]
				break
			}
		}
		if sessionID == "" && initialID != "" && a.Sessions.HasTopLevelSession(plan.Agent, initialID) {
			sessionID = initialID
		}
	} else if (runErr == nil || result.ExitCode >= 0) && initialID != "" && a.Sessions.HasTopLevelSession(plan.Agent, initialID) {
		sessionID = initialID
	}
	if sessionID != "" {
		a.logSessionTrackingError(a.Sessions.SaveClosed(plan.Agent, sessionID, closedAt))
	}
	if options.Interactive && os.Getenv("SM_HOST_AGENT_DIR") == "" && !reloadActionActive.Load() && result.ExitCode >= 0 && a.Stdin != nil {
		if _, hasClosed, err := a.Sessions.LatestClosed(); (err == nil && hasClosed) || len(subagents.OwnedAgents(a.presetHome(), ensureOuterOwner())) > 0 {
			result, runErr = a.reloadMenu(ctx, result, runErr)
		}
	}
	return result, runErr
}

func (a App) reloadMenu(ctx context.Context, result runtime.CommandResult, runErr error) (runtime.CommandResult, error) {
	reader := bufio.NewReader(a.Stdin)
	for {
		ownedCount := len(subagents.OwnedAgents(a.presetHome(), ensureOuterOwner()))
		title := "Session closed"
		help := "Choose an action · q/Esc quits"
		quitLabel := "[q] Quit"
		if ownedCount > 0 {
			title = "Attached SessionMan agents"
			help = "Choose an action · Esc cancels and keeps agents attached"
			quitLabel = "[q] Quit and stop attached agents"
		}
		rows := []contentRow{
			{text: "[t] Trim & reload the last session", itemIndex: 0},
			{text: "[r] Resume the last session", itemIndex: 1},
			{text: "[m] Manual session load", itemIndex: 2},
			{text: quitLabel, itemIndex: 3},
		}
		index, _, err := a.runSelector(reader, selector{title: title, help: help, marker: "> ", shortcuts: map[rune]int{'t': 0, 'T': 0, 'r': 1, 'R': 1, 'm': 2, 'M': 2, 'q': 3, 'Q': 3}}, rows, len(rows), errors.New("no actions available"))
		if errors.Is(err, errSelectionCancelled) || errors.Is(err, io.EOF) {
			return result, runErr
		}
		if err != nil {
			fmt.Fprintf(a.Stderr, "sm: reload menu: %v\n", err)
			return result, runErr
		}
		if index == 3 {
			if ownedCount > 0 {
				if err := subagents.StopOwnedAgents(a.presetHome(), ensureOuterOwner()); err != nil {
					fmt.Fprintf(a.Stderr, "sm: stop attached agents: %v\n", err)
					continue
				}
			}
			return result, runErr
		}
		reloadActionActive.Store(true)
		var actionErr error
		switch index {
		case 0:
			actionErr = a.lastSessionInteractive(ctx, reader, true, false, false)
		case 1:
			actionErr = a.lastSessionInteractive(ctx, reader, false, false, false)
		case 2:
			actionErr = a.lastSessionInteractive(ctx, reader, false, true, false)
		}
		reloadActionActive.Store(false)
		if actionErr != nil && !errors.Is(actionErr, errSelectionCancelled) {
			fmt.Fprintf(a.Stderr, "sm: session reload: %v\n", actionErr)
		}
	}
}

func resumeSessionID(agent, token string) string {
	if agent != "pi" || !strings.HasSuffix(token, ".jsonl") {
		return token
	}
	file, err := os.Open(token)
	if err != nil {
		return ""
	}
	defer file.Close()
	line := bufio.NewScanner(file)
	var header struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	if !line.Scan() || json.Unmarshal(line.Bytes(), &header) != nil || header.Type != "session" {
		return ""
	}
	return header.ID
}

func (a App) logSessionTrackingError(err error) {
	if err != nil && (a.debug || os.Getenv("SM_LOG") == "debug") {
		fmt.Fprintf(a.Stderr, "sm: track interactive session: %v\n", err)
	}
}

func observeSession(plan runtime.CommandPlan, report string) (runtime.CommandPlan, error) {
	plan.Env = withPlanEnv(plan.Env, sessionReportEnv, report)
	switch plan.Agent {
	case "agy", "pi":
		return plan, nil
	case "claude", "codex":
		executable, err := os.Executable()
		if err != nil {
			return plan, err
		}
		command := shellHookArg(executable) + " hook __session_start " + plan.Agent
		if plan.Agent == "codex" {
			plan.Args, err = addCodexSessionObserver(plan.Args, command)
			return plan, err
		}
		root := filepath.Dir(report)
		if err := writeClaudeSessionObserver(root, command); err != nil {
			return plan, err
		}
		plan.Args = append([]string{"--plugin-dir", root}, plan.Args...)
	}
	return plan, nil
}

func withPlanEnv(env map[string]string, name, value string) map[string]string {
	merged := make(map[string]string, len(env)+1)
	for key, item := range env {
		merged[key] = item
	}
	merged[name] = value
	return merged
}

func shellHookArg(value string) string {
	if goruntime.GOOS == "windows" {
		return `"` + strings.ReplaceAll(value, `"`, `\"`) + `"`
	}
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func writeClaudeSessionObserver(root, command string) error {
	for _, subdir := range []string{".claude-plugin", "hooks"} {
		if err := os.Mkdir(filepath.Join(root, subdir), 0700); err != nil {
			return err
		}
	}
	manifest := filepath.Join(root, ".claude-plugin", "plugin.json")
	if err := os.WriteFile(manifest, []byte(`{"name":"sessionman-session"}`), 0600); err != nil {
		return err
	}
	config := fmt.Sprintf(`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":%s}]}]}}`, jsonString(command))
	return os.WriteFile(filepath.Join(root, "hooks", "hooks.json"), []byte(config), 0600)
}

func jsonString(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func (a App) captureSessionStart(args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return fmt.Errorf("invalid session start callback")
	}
	agent := args[0]
	switch agent {
	case "agy", "claude", "codex":
	default:
		return fmt.Errorf("invalid session start callback")
	}
	var report string
	if len(args) == 2 {
		report = strings.TrimSpace(args[1])
	} else {
		report = strings.TrimSpace(os.Getenv(sessionReportEnv))
	}
	if report == "" {
		return nil
	}
	payload, err := io.ReadAll(a.Stdin)
	if err != nil {
		return err
	}
	return recordSessionStart(agent, report, payload)
}

func sessionHistoryPath(report string) string {
	return report + ".history"
}

func readReportedSessionIDs(report string) ([]string, bool, error) {
	var ids []string
	var found bool
	if data, err := os.ReadFile(sessionHistoryPath(report)); err == nil {
		found = true
		for _, line := range strings.Split(string(data), "\n") {
			if id := strings.TrimSpace(line); id != "" {
				ids = append(ids, id)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	if data, err := os.ReadFile(report); err == nil {
		found = true
		if id := strings.TrimSpace(string(data)); id != "" && (len(ids) == 0 || ids[len(ids)-1] != id) {
			ids = append(ids, id)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	return ids, found, nil
}

func appendReportedSessionID(report, sessionID string) error {
	file, err := os.OpenFile(sessionHistoryPath(report), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, writeErr := io.WriteString(file, sessionID+"\n")
	return errors.Join(writeErr, file.Close())
}

func recordSessionStart(agent, report string, payload []byte) error {
	event, err := hooks.Decode(agent, "SessionStart", payload)
	if err != nil {
		return err
	}
	if event.SessionID == "" || event.ParentSessionID != "" {
		return nil
	}
	if err := appendReportedSessionID(report, event.SessionID); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(report), "session-id-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := io.WriteString(file, event.SessionID)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), report)
}
