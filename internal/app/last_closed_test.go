package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xhcz/sessionman/internal/drivers"
	"github.com/xhcz/sessionman/internal/fslink"
	"github.com/xhcz/sessionman/internal/hooks"
	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/presets"
	"github.com/xhcz/sessionman/internal/runtime"
	"github.com/xhcz/sessionman/internal/sessions"
	"github.com/xhcz/sessionman/internal/subagents"
)

func isolateLastClosedEnv(t *testing.T, home string) {
	t.Helper()
	for _, name := range nativedirs.IsolatedEnvNames() {
		t.Setenv(name, "")
	}
	t.Setenv("HOME", home)
	if err := nativedirs.ApplyToProcess(nativedirs.Dirs{}); err != nil {
		t.Fatalf("reset nativedirs: %v", err)
	}
}

func seedLastClosedClaudeSession(t *testing.T, home, workspace, sessionID string, turns int) {
	t.Helper()
	baseTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	msgs := make([]sessions.Message, 0, turns*2)
	prevID := ""
	for i := 1; i <= turns; i++ {
		uID := fmt.Sprintf("u-%d", i)
		aID := fmt.Sprintf("a-%d", i)
		msgs = append(msgs,
			sessions.Message{
				ID:        uID,
				ParentID:  prevID,
				Role:      "user",
				Content:   []sessions.ContentBlock{{Type: "text", Text: fmt.Sprintf("user prompt turn %d", i)}},
				Timestamp: baseTime.Add(time.Duration(i*2-1) * time.Minute).Format(time.RFC3339Nano),
			},
			sessions.Message{
				ID:        aID,
				ParentID:  uID,
				Role:      "assistant",
				Content:   []sessions.ContentBlock{{Type: "text", Text: fmt.Sprintf("assistant reply turn %d", i)}},
				Timestamp: baseTime.Add(time.Duration(i*2) * time.Minute).Format(time.RFC3339Nano),
			},
		)
		prevID = aID
	}
	detail := sessions.Session{
		ID:           sessionID,
		Provider:     "claude",
		Workspace:    workspace,
		StartedAt:    baseTime.Format(time.RFC3339Nano),
		UpdatedAt:    baseTime.Add(time.Duration(turns*2) * time.Minute).Format(time.RFC3339Nano),
		MessageCount: len(msgs),
		Messages:     msgs,
	}
	records := sessions.SerializeClaude(detail)
	projectDir := filepath.Join(home, ".claude", "projects", strings.ReplaceAll(workspace, "/", "-"))
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(projectDir, sessionID+".jsonl")
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, rec := range records {
		if err := enc.Encode(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setupLastClosedTestEnv(t *testing.T) (home, workspace string, runner *trackingFakeRunner, newApp func() (App, *bytes.Buffer, *bytes.Buffer)) {
	t.Helper()
	root := t.TempDir()
	home = filepath.Join(root, "home")
	workspace = filepath.Join(root, "workspace")
	binDir := filepath.Join(root, "bin")
	for _, dir := range []string{home, workspace, binDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	isolateLastClosedEnv(t, home)
	t.Setenv("SM_CLI_INSTALL_ROOT", "")
	for _, name := range []string{"claude", "pi"} {
		script := filepath.Join(binDir, name)
		if err := os.WriteFile(script, []byte("#!/bin/sh\necho 1.0.0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	runner = &trackingFakeRunner{}
	newApp = func() (App, *bytes.Buffer, *bytes.Buffer) {
		var stdout, stderr bytes.Buffer
		application := App{
			Registry: drivers.NewRegistry(),
			Sessions: sessions.Service{HomeDir: home},
			Runner:   runner,
			Stdin:    strings.NewReader(""),
			Stdout:   &stdout,
			Stderr:   &stderr,
			Output:   OutputText,
		}
		return application, &stdout, &stderr
	}
	return home, workspace, runner, newApp
}

func lastClosedFlagValue(args []string, flag string) string {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) {
	return 0, errors.New("stdin should not be read")
}

type trackingFakeRunner struct {
	mu      sync.Mutex
	plans   []runtime.CommandPlan
	execute func(ctx context.Context, plan runtime.CommandPlan, options runtime.ExecuteOptions) (runtime.CommandResult, error)
}

func (r *trackingFakeRunner) Execute(ctx context.Context, plan runtime.CommandPlan, options runtime.ExecuteOptions) (runtime.CommandResult, error) {
	r.mu.Lock()
	r.plans = append(r.plans, plan)
	fn := r.execute
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, plan, options)
	}
	return runtime.CommandResult{ExitCode: 0}, nil
}

func TestCaptureSessionStartEnvAndBackwardCompat(t *testing.T) {
	t.Run("1-arg env var works for claude, codex, and agy", func(t *testing.T) {
		cases := []struct {
			agent   string
			payload string
			wantID  string
		}{
			{
				agent:   "claude",
				payload: `{"hook_event_name":"SessionStart","session_id":"claude-sess-1"}`,
				wantID:  "claude-sess-1",
			},
			{
				agent:   "codex",
				payload: `{"hook_event_name":"SessionStart","session_id":"codex-sess-2"}`,
				wantID:  "codex-sess-2",
			},
			{
				agent:   "agy",
				payload: `{"conversationId":"agy-conv-3"}`,
				wantID:  "agy-conv-3",
			},
		}
		for _, tc := range cases {
			t.Run(tc.agent, func(t *testing.T) {
				report := filepath.Join(t.TempDir(), "session-id")
				t.Setenv(hooks.SessionReportEnv, report)

				var stdout, stderr bytes.Buffer
				application := App{
					Stdin:  strings.NewReader(tc.payload),
					Stdout: &stdout,
					Stderr: &stderr,
				}
				if err := application.captureSessionStart([]string{tc.agent}); err != nil {
					t.Fatalf("captureSessionStart(%s): %v", tc.agent, err)
				}
				data, err := os.ReadFile(report)
				if err != nil {
					t.Fatalf("read report: %v", err)
				}
				if got := strings.TrimSpace(string(data)); got != tc.wantID {
					t.Fatalf("report = %q, want %q", got, tc.wantID)
				}
			})
		}
	})

	t.Run("empty SM_SESSION_REPORT is a no-op without reading stdin", func(t *testing.T) {
		t.Setenv(hooks.SessionReportEnv, "")
		for _, agent := range []string{"agy", "claude", "codex"} {
			application := App{Stdin: errReader{}, Stdout: io.Discard, Stderr: io.Discard}
			if err := application.captureSessionStart([]string{agent}); err != nil {
				t.Fatalf("captureSessionStart(%s) with empty env: %v", agent, err)
			}
		}
	})

	t.Run("subagent parent session ID is ignored", func(t *testing.T) {
		cases := []struct {
			agent   string
			payload string
		}{
			{agent: "claude", payload: `{"hook_event_name":"SessionStart","session_id":"child-1","parent_session_id":"parent-1"}`},
			{agent: "codex", payload: `{"hook_event_name":"SessionStart","session_id":"child-2","parent_session_id":"parent-2"}`},
			{agent: "agy", payload: `{"conversationId":"child-3","parentConversationId":"parent-3"}`},
		}
		for _, tc := range cases {
			t.Run(tc.agent, func(t *testing.T) {
				report := filepath.Join(t.TempDir(), "session-id")
				t.Setenv(hooks.SessionReportEnv, report)
				application := App{Stdin: strings.NewReader(tc.payload), Stdout: io.Discard, Stderr: io.Discard}
				if err := application.captureSessionStart([]string{tc.agent}); err != nil {
					t.Fatalf("captureSessionStart(%s): %v", tc.agent, err)
				}
				if _, err := os.Stat(report); !os.IsNotExist(err) {
					t.Fatalf("subagent event unexpectedly wrote report file: err=%v", err)
				}
			})
		}
	})

	t.Run("backward-compat 2-arg form works", func(t *testing.T) {
		t.Setenv(hooks.SessionReportEnv, "")
		report := filepath.Join(t.TempDir(), "session-id")
		application := App{
			Stdin:  strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"compat-id-9"}`),
			Stdout: io.Discard,
			Stderr: io.Discard,
		}
		if err := application.captureSessionStart([]string{"claude", report}); err != nil {
			t.Fatalf("captureSessionStart 2-arg: %v", err)
		}
		data, err := os.ReadFile(report)
		if err != nil {
			t.Fatalf("read report: %v", err)
		}
		if got := strings.TrimSpace(string(data)); got != "compat-id-9" {
			t.Fatalf("report = %q, want compat-id-9", got)
		}
	})

	t.Run("invalid args rejected", func(t *testing.T) {
		application := App{Stdin: strings.NewReader("{}"), Stdout: io.Discard, Stderr: io.Discard}
		for _, args := range [][]string{nil, {"pi"}, {"unknown"}, {"claude", "a", "b"}} {
			if err := application.captureSessionStart(args); err == nil {
				t.Fatalf("captureSessionStart(%v) succeeded, want error", args)
			}
		}
	})
}

func TestObserveSessionAllTrackedAgents(t *testing.T) {
	t.Run("claude sets SM_SESSION_REPORT and static command in plugin hooks.json", func(t *testing.T) {
		dir := t.TempDir()
		report := filepath.Join(dir, "session-id")
		plan, err := observeSession(runtime.CommandPlan{Agent: "claude", Executable: "claude", Args: []string{"--model", "sonnet"}}, report)
		if err != nil {
			t.Fatalf("observeSession(claude): %v", err)
		}
		if plan.Env[hooks.SessionReportEnv] != report {
			t.Fatalf("SM_SESSION_REPORT = %q, want %q", plan.Env[hooks.SessionReportEnv], report)
		}
		if len(plan.Args) < 2 || plan.Args[0] != "--plugin-dir" || plan.Args[1] != dir {
			t.Fatalf("claude args = %v, want leading --plugin-dir %s", plan.Args, dir)
		}
		hooksJSON, err := os.ReadFile(filepath.Join(dir, "hooks", "hooks.json"))
		if err != nil {
			t.Fatalf("read hooks.json: %v", err)
		}
		if !strings.Contains(string(hooksJSON), "hook __session_start claude") {
			t.Fatalf("claude hooks.json = %s, want static hook __session_start claude", string(hooksJSON))
		}
		if strings.Contains(string(hooksJSON), report) {
			t.Fatalf("claude hooks.json unexpectedly embedded dynamic report path %q: %s", report, string(hooksJSON))
		}
	})

	t.Run("codex sets SM_SESSION_REPORT and static command in -c hooks", func(t *testing.T) {
		report := filepath.Join(t.TempDir(), "session-id")
		plan, err := observeSession(runtime.CommandPlan{Agent: "codex", Executable: "codex"}, report)
		if err != nil {
			t.Fatalf("observeSession(codex): %v", err)
		}
		if plan.Env[hooks.SessionReportEnv] != report {
			t.Fatalf("SM_SESSION_REPORT = %q, want %q", plan.Env[hooks.SessionReportEnv], report)
		}
		joined := strings.Join(plan.Args, " ")
		if !strings.Contains(joined, "hooks.SessionStart=") || !strings.Contains(joined, "hooks.state=") {
			t.Fatalf("codex args = %v, want hooks.SessionStart and hooks.state", plan.Args)
		}
		if !strings.Contains(joined, "hook __session_start codex") {
			t.Fatalf("codex args = %v, want static hook __session_start codex", plan.Args)
		}
		if strings.Contains(joined, report) {
			t.Fatalf("codex args unexpectedly embedded dynamic report path %q: %v", report, plan.Args)
		}
	})

	t.Run("pi and agy set SM_SESSION_REPORT without extra flags", func(t *testing.T) {
		for _, agent := range []string{"pi", "agy"} {
			report := filepath.Join(t.TempDir(), "session-id")
			origArgs := []string{"--flag", "val"}
			plan, err := observeSession(runtime.CommandPlan{Agent: agent, Executable: agent, Args: origArgs}, report)
			if err != nil {
				t.Fatalf("observeSession(%s): %v", agent, err)
			}
			if plan.Env[hooks.SessionReportEnv] != report {
				t.Fatalf("%s SM_SESSION_REPORT = %q, want %q", agent, plan.Env[hooks.SessionReportEnv], report)
			}
			if !slices.Equal(plan.Args, origArgs) {
				t.Fatalf("%s args mutated: got %v, want %v", agent, plan.Args, origArgs)
			}
		}
	})
}

func TestExecuteTrackedSessionValidationAndExitRetention(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	isolateLastClosedEnv(t, home)

	validID1 := "11111111-1111-4111-8111-111111111111"
	validID2 := "22222222-2222-4222-8222-222222222222"
	ghostID := "99999999-9999-4999-8999-999999999999"
	seedLastClosedClaudeSession(t, home, workspace, validID1, 2)
	seedLastClosedClaudeSession(t, home, workspace, validID2, 2)

	runner := &trackingFakeRunner{}
	var stdout, stderr bytes.Buffer
	application := App{
		Registry: drivers.NewRegistry(),
		Sessions: sessions.Service{HomeDir: home},
		Runner:   runner,
		Stdin:    strings.NewReader(""),
		Stdout:   &stdout,
		Stderr:   &stderr,
	}

	// 1. Valid new session reported & present on disk -> saved.
	runner.execute = func(_ context.Context, plan runtime.CommandPlan, _ runtime.ExecuteOptions) (runtime.CommandResult, error) {
		report := plan.Env[hooks.SessionReportEnv]
		if err := os.WriteFile(report, []byte(validID1+"\n"), 0o600); err != nil {
			t.Fatalf("write report: %v", err)
		}
		return runtime.CommandResult{ExitCode: 0}, nil
	}
	if _, err := application.executeTrackedSession(context.Background(), runtime.CommandPlan{Agent: "claude", Executable: "claude"}, runtime.ExecuteOptions{Interactive: true}, ""); err != nil {
		t.Fatalf("executeTrackedSession valid new: %v", err)
	}
	got, ok, err := application.Sessions.LatestClosed()
	if err != nil || !ok || got.Agent != "claude" || got.ID != validID1 {
		t.Fatalf("after valid new session: LatestClosed() = %+v, ok=%v, err=%v; want claude/%s", got, ok, err, validID1)
	}

	// 2. Empty/ghost session (reported ID does NOT exist on disk) -> must NOT overwrite prior valid sm last!
	runner.execute = func(_ context.Context, plan runtime.CommandPlan, _ runtime.ExecuteOptions) (runtime.CommandResult, error) {
		report := plan.Env[hooks.SessionReportEnv]
		if err := os.WriteFile(report, []byte(ghostID+"\n"), 0o600); err != nil {
			t.Fatalf("write report: %v", err)
		}
		return runtime.CommandResult{ExitCode: 0}, nil
	}
	if _, err := application.executeTrackedSession(context.Background(), runtime.CommandPlan{Agent: "claude", Executable: "claude"}, runtime.ExecuteOptions{Interactive: true}, ""); err != nil {
		t.Fatalf("executeTrackedSession ghost: %v", err)
	}
	got, ok, err = application.Sessions.LatestClosed()
	if err != nil || !ok || got.ID != validID1 {
		t.Fatalf("ghost session overwrote prior valid session: LatestClosed() = %+v, ok=%v, err=%v; want %s", got, ok, err, validID1)
	}

	// 3. Non-zero exit (e.g., Ctrl-C exit code 130) STILL saves valid session on disk.
	time.Sleep(5 * time.Millisecond)
	runner.execute = func(_ context.Context, plan runtime.CommandPlan, _ runtime.ExecuteOptions) (runtime.CommandResult, error) {
		report := plan.Env[hooks.SessionReportEnv]
		if err := os.WriteFile(report, []byte(validID2+"\n"), 0o600); err != nil {
			t.Fatalf("write report: %v", err)
		}
		return runtime.CommandResult{ExitCode: 130}, errors.New("exit status 130")
	}
	res, runErr := application.executeTrackedSession(context.Background(), runtime.CommandPlan{Agent: "claude", Executable: "claude"}, runtime.ExecuteOptions{Interactive: true}, "")
	if runErr == nil || res.ExitCode != 130 {
		t.Fatalf("expected non-zero exit 130, got res=%+v err=%v", res, runErr)
	}
	got, ok, err = application.Sessions.LatestClosed()
	if err != nil || !ok || got.ID != validID2 {
		t.Fatalf("non-zero exit failed to save valid session: LatestClosed() = %+v, ok=%v, err=%v; want %s", got, ok, err, validID2)
	}

	// 4. Resumed session fallback when report is NOT written:
	//    a) Failed-to-start (ExitCode == -1) must NOT save/overwrite.
	time.Sleep(5 * time.Millisecond)
	runner.execute = func(_ context.Context, _ runtime.CommandPlan, _ runtime.ExecuteOptions) (runtime.CommandResult, error) {
		return runtime.CommandResult{ExitCode: -1}, errors.New("exec: not found")
	}
	_, _ = application.executeTrackedSession(context.Background(), runtime.CommandPlan{Agent: "claude", Executable: "claude"}, runtime.ExecuteOptions{Interactive: true}, validID1)
	got, ok, err = application.Sessions.LatestClosed()
	if err != nil || !ok || got.ID != validID2 {
		t.Fatalf("failed-to-start resumed session overwrote last: got %+v, want %s", got, validID2)
	}

	//    b) Actually ran (non-zero ExitCode >= 0) without report -> keeps resumed sessionID.
	time.Sleep(5 * time.Millisecond)
	runner.execute = func(_ context.Context, _ runtime.CommandPlan, _ runtime.ExecuteOptions) (runtime.CommandResult, error) {
		return runtime.CommandResult{ExitCode: 1}, errors.New("exit status 1")
	}
	_, _ = application.executeTrackedSession(context.Background(), runtime.CommandPlan{Agent: "claude", Executable: "claude"}, runtime.ExecuteOptions{Interactive: true}, validID1)
	got, ok, err = application.Sessions.LatestClosed()
	if err != nil || !ok || got.ID != validID1 {
		t.Fatalf("resumed session with exit code 1 did not save: got %+v, ok=%v, err=%v; want %s", got, ok, err, validID1)
	}
}

func TestExecuteTrackedSessionConcurrentDistinctReports(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	isolateLastClosedEnv(t, home)

	idA := "aaaaaaaa-1111-4111-8111-111111111111"
	idB := "bbbbbbbb-2222-4222-8222-222222222222"
	seedLastClosedClaudeSession(t, home, workspace, idA, 1)
	seedLastClosedClaudeSession(t, home, workspace, idB, 1)

	var mu sync.Mutex
	reports := map[string]string{}
	started := make(chan struct{}, 2)
	release := make(chan struct{})

	runner := &trackingFakeRunner{
		execute: func(_ context.Context, plan runtime.CommandPlan, _ runtime.ExecuteOptions) (runtime.CommandResult, error) {
			report := plan.Env[hooks.SessionReportEnv]
			id := plan.Args[len(plan.Args)-1]
			mu.Lock()
			reports[id] = report
			mu.Unlock()
			if err := os.WriteFile(report, []byte(id), 0o600); err != nil {
				return runtime.CommandResult{ExitCode: 1}, err
			}
			started <- struct{}{}
			<-release
			return runtime.CommandResult{ExitCode: 0}, nil
		},
	}

	application := App{
		Registry: drivers.NewRegistry(),
		Sessions: sessions.Service{HomeDir: home},
		Runner:   runner,
		Stdin:    strings.NewReader(""),
		Stdout:   io.Discard,
		Stderr:   io.Discard,
	}

	var wg sync.WaitGroup
	for _, id := range []string{idA, idB} {
		wg.Add(1)
		go func(sessionID string) {
			defer wg.Done()
			_, _ = application.executeTrackedSession(context.Background(), runtime.CommandPlan{Agent: "claude", Executable: "claude", Args: []string{sessionID}}, runtime.ExecuteOptions{Interactive: false}, "")
		}(id)
	}
	<-started
	<-started
	close(release)
	wg.Wait()

	if reports[idA] == "" || reports[idB] == "" || reports[idA] == reports[idB] {
		t.Fatalf("expected distinct SM_SESSION_REPORT paths, got %v", reports)
	}
	got, ok, err := application.Sessions.LatestClosed()
	if err != nil || !ok || (got.ID != idA && got.ID != idB) {
		t.Fatalf("LatestClosed() after concurrent runs = %+v, ok=%v, err=%v", got, ok, err)
	}
}

func TestInjectAgySessionManLeaseLocking(t *testing.T) {
	home := t.TempDir()
	isolateLastClosedEnv(t, home)

	linkPath := filepath.Join(home, ".gemini", "config", "plugins", "sessionman")
	stateDir := filepath.Join(home, ".local", "state", "sessionman", "agy-plugin")
	pluginDir := filepath.Join(stateDir, "plugin")
	leasesDir := filepath.Join(stateDir, "leases")

	// Acquire two concurrent leases.
	release1, err := injectAgySessionMan(home, true, false)
	if err != nil {
		t.Fatalf("injectAgySessionMan #1: %v", err)
	}
	release2, err := injectAgySessionMan(home, true, false)
	if err != nil {
		release1()
		t.Fatalf("injectAgySessionMan #2: %v", err)
	}

	// Verify link points to pluginDir and hooks.json contains __session_start agy.
	if owned, err := fslink.PointsTo(linkPath, pluginDir); err != nil || !owned {
		t.Fatalf("fslink.PointsTo(%s, %s) = %v, err=%v; want true, nil", linkPath, pluginDir, owned, err)
	}
	hooksData, err := os.ReadFile(filepath.Join(pluginDir, "hooks.json"))
	if err != nil {
		t.Fatalf("read mounted agy hooks.json: %v", err)
	}
	var parsed struct {
		SessionMan struct {
			SessionStart []struct {
				Command string `json:"command"`
			} `json:"SessionStart"`
		} `json:"sessionman"`
	}
	if err := json.Unmarshal(hooksData, &parsed); err != nil {
		t.Fatalf("parse hooks.json: %v", err)
	}
	if len(parsed.SessionMan.SessionStart) == 0 || !strings.Contains(parsed.SessionMan.SessionStart[0].Command, "hook __session_start agy") {
		t.Fatalf("native agy plugin hooks.json missing __session_start agy: %s", string(hooksData))
	}

	// Plant a stale unlocked .lease file (simulating a crashed process).
	staleLease := filepath.Join(leasesDir, "999999-stale.lease")
	if err := os.WriteFile(staleLease, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Release #1: lease #2 is still locked, so symlink MUST remain; stale lease gets cleaned up.
	release1()
	if owned, err := fslink.PointsTo(linkPath, pluginDir); err != nil || !owned {
		t.Fatalf("symlink removed prematurely while lease #2 still active: owned=%v err=%v", owned, err)
	}
	if _, err := os.Stat(staleLease); !os.IsNotExist(err) {
		t.Fatalf("stale unlocked lease file was not cleaned up: err=%v", err)
	}

	// Release #2 (last live lease): symlink MUST now be removed.
	release2()
	if _, err := os.Lstat(linkPath); !os.IsNotExist(err) {
		t.Fatalf("symlink %s still exists after all leases released: err=%v", linkPath, err)
	}
}

func TestLastSessionToleratesCatalogError(t *testing.T) {
	home, workspace, runner, newApp := setupLastClosedTestEnv(t)
	validID := "55555555-6666-4777-8888-999999999999"
	seedLastClosedClaudeSession(t, home, workspace, validID, 2)

	// Create a directory named corrupt.jsonl in the same claude projects tree so discovery
	// fails on that entry and returns a partial *sessions.CatalogError alongside validID.
	projectDir := filepath.Join(home, ".claude", "projects", strings.ReplaceAll(workspace, "/", "-"))
	if err := os.MkdirAll(filepath.Join(projectDir, "corrupt.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := presets.Create(home, presets.Preset{
		Name:        "claude-test",
		Agent:       "claude",
		Model:       "sonnet",
		Effort:      "medium",
		Description: "test preset",
	}); err != nil {
		t.Fatalf("create preset: %v", err)
	}
	t.Setenv("SM_SUBAGENT_HOME", home)

	application, _, stderr := newApp()
	application.Stdin = strings.NewReader("k1\n")
	if err := application.Sessions.SaveClosed("claude", validID, time.Now().UTC()); err != nil {
		t.Fatalf("SaveClosed: %v", err)
	}
	if err := application.Run(context.Background(), []string{"last"}); err != nil {
		t.Fatalf("sm last with partial catalog error failed: %v", err)
	}
	if !strings.Contains(stderr.String(), "warning: partial session catalog:") {
		t.Fatalf("stderr = %q, want partial catalog warning", stderr.String())
	}
	if len(runner.plans) != 1 {
		t.Fatalf("runner calls = %d, want 1", len(runner.plans))
	}
	if got := lastClosedFlagValue(runner.plans[0].Args, "--resume"); got != validID {
		t.Fatalf("resumed token = %q, want %q", got, validID)
	}
}

func TestReloadMenuQuitWithStoppedAgent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SM_SUBAGENT_HOME", home)
	ownerID := ensureOuterOwner()
	agentDir := subagents.AgentDir(home, "ax-stopped")
	if err := subagents.WriteMeta(agentDir, subagents.AgentMeta{
		ID:      "ax-stopped",
		OwnerID: ownerID,
		Socket:  filepath.Join(agentDir, "control.sock"),
	}); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}

	var stderr bytes.Buffer
	application := App{
		Stdin:  strings.NewReader("q\n"),
		Stdout: io.Discard,
		Stderr: &stderr,
	}
	wantResult := runtime.CommandResult{ExitCode: 0}
	result, err := application.reloadMenu(context.Background(), wantResult, nil)
	if err != nil {
		t.Fatalf("reloadMenu: %v", err)
	}
	if result.ExitCode != wantResult.ExitCode {
		t.Fatalf("result.ExitCode = %d, want %d", result.ExitCode, wantResult.ExitCode)
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}
	if got := subagents.OwnedAgents(home, ownerID); len(got) != 0 {
		t.Fatalf("OwnedAgents = %d, want 0", len(got))
	}
}

func TestReloadMenuEscCancelsAndKeepsAgents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SM_SUBAGENT_HOME", home)
	ownerID := ensureOuterOwner()
	agentDir := subagents.AgentDir(home, "ax-attached")
	if err := subagents.WriteMeta(agentDir, subagents.AgentMeta{
		ID:      "ax-attached",
		OwnerID: ownerID,
		Socket:  filepath.Join(agentDir, "control.sock"),
	}); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}

	var stderr bytes.Buffer
	application := App{
		Stdin:  strings.NewReader("\x1b"),
		Stdout: io.Discard,
		Stderr: &stderr,
	}
	wantResult := runtime.CommandResult{ExitCode: 0}
	result, err := application.reloadMenu(context.Background(), wantResult, nil)
	if err != nil {
		t.Fatalf("reloadMenu: %v", err)
	}
	if result.ExitCode != wantResult.ExitCode {
		t.Fatalf("result.ExitCode = %d, want %d", result.ExitCode, wantResult.ExitCode)
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}
	if got := subagents.OwnedAgents(home, ownerID); len(got) != 1 {
		t.Fatalf("OwnedAgents = %d, want 1 (kept attached)", len(got))
	}
}

func TestLastSessionPromptsLoadModeForSmallSession(t *testing.T) {
	home, workspace, runner, newApp := setupLastClosedTestEnv(t)
	validID := "77777777-8888-4999-aaaa-bbbbbbbbbbbb"
	seedLastClosedClaudeSession(t, home, workspace, validID, 2)

	if err := presets.Create(home, presets.Preset{
		Name:        "claude-test",
		Agent:       "claude",
		Model:       "sonnet",
		Effort:      "medium",
		Description: "test preset",
	}); err != nil {
		t.Fatalf("create preset: %v", err)
	}
	t.Setenv("SM_SUBAGENT_HOME", home)

	t.Run("prompts mode on small session and cancels on Esc", func(t *testing.T) {
		application, stdout, _ := newApp()
		application.Stdin = strings.NewReader("\x1b")
		if err := application.Sessions.SaveClosed("claude", validID, time.Now().UTC()); err != nil {
			t.Fatalf("SaveClosed: %v", err)
		}
		err := application.Run(context.Background(), []string{"last"})
		if err == nil || !strings.Contains(err.Error(), "cancelled") {
			t.Fatalf("err = %v, want cancelled error", err)
		}
		out := stdout.String()
		if !strings.Contains(out, "[a] Auto offload") || !strings.Contains(out, "[k] Keep all") || !strings.Contains(out, "[m] Manual") {
			t.Fatalf("stdout = %q, want load mode prompt", out)
		}
		if len(runner.plans) != 0 {
			t.Fatalf("runner calls = %d, want 0", len(runner.plans))
		}
	})

	t.Run("keep all proceeds to selector", func(t *testing.T) {
		runner.plans = nil
		application, stdout, _ := newApp()
		application.Stdin = strings.NewReader("k1\n")
		if err := application.Sessions.SaveClosed("claude", validID, time.Now().UTC()); err != nil {
			t.Fatalf("SaveClosed: %v", err)
		}
		if err := application.Run(context.Background(), []string{"last"}); err != nil {
			t.Fatalf("sm last: %v", err)
		}
		out := stdout.String()
		if !strings.Contains(out, "Load session · 2 turns") {
			t.Fatalf("stdout = %q, want Load session · 2 turns", out)
		}
		if len(runner.plans) != 1 {
			t.Fatalf("runner calls = %d, want 1", len(runner.plans))
		}
		if got := lastClosedFlagValue(runner.plans[0].Args, "--resume"); got != validID {
			t.Fatalf("resumed token = %q, want %q", got, validID)
		}
	})
}

func TestExecuteTrackedSessionReloadMenuWithoutSubagents(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	isolateLastClosedEnv(t, home)
	t.Setenv("SM_SUBAGENT_HOME", home)
	t.Setenv("SM_HOST_AGENT_DIR", "")

	validID := "33333333-4444-4555-8666-777777777777"
	seedLastClosedClaudeSession(t, home, workspace, validID, 2)

	runner := &trackingFakeRunner{
		execute: func(_ context.Context, plan runtime.CommandPlan, _ runtime.ExecuteOptions) (runtime.CommandResult, error) {
			report := plan.Env[hooks.SessionReportEnv]
			if err := os.WriteFile(report, []byte(validID+"\n"), 0o600); err != nil {
				return runtime.CommandResult{ExitCode: 1}, err
			}
			return runtime.CommandResult{ExitCode: 0}, nil
		},
	}

	var stdout, stderr bytes.Buffer
	application := App{
		Registry: drivers.NewRegistry(),
		Sessions: sessions.Service{HomeDir: home},
		Runner:   runner,
		Stdin:    strings.NewReader("q\n"),
		Stdout:   &stdout,
		Stderr:   &stderr,
	}

	res, err := application.executeTrackedSession(context.Background(), runtime.CommandPlan{Agent: "claude", Executable: "claude"}, runtime.ExecuteOptions{Interactive: true}, "")
	if err != nil {
		t.Fatalf("executeTrackedSession: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0", res.ExitCode)
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "Session closed") || !strings.Contains(out, "[t] Trim & reload the last session") || !strings.Contains(out, "[q] Quit") {
		t.Fatalf("stdout = %q, want reload menu without subagents", out)
	}
}

func TestExecuteTrackedSessionSkipsAgySubagentAndKeepsParent(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	isolateLastClosedEnv(t, home)

	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	appDataDir := filepath.Join(home, ".gemini", "antigravity-cli")
	parentID, err := sessions.WriteAgySessionFile(sessions.Session{
		Provider:     "agy",
		Workspace:    workspace,
		StartedAt:    now,
		UpdatedAt:    now,
		MessageCount: 1,
		Messages: []sessions.Message{{
			ID:        "u-parent",
			Role:      "user",
			Content:   []sessions.ContentBlock{{Type: "text", Text: "parent"}},
			Timestamp: now,
		}},
	}, appDataDir)
	if err != nil {
		t.Fatalf("WriteAgySessionFile parent: %v", err)
	}
	childID, err := sessions.WriteAgySessionFile(sessions.Session{
		Provider:     "agy",
		Workspace:    workspace,
		StartedAt:    now,
		UpdatedAt:    now,
		MessageCount: 1,
		Messages: []sessions.Message{{
			ID:        "u-child",
			Role:      "user",
			Content:   []sessions.ContentBlock{{Type: "text", Text: "child"}},
			Timestamp: now,
		}},
	}, appDataDir)
	if err != nil {
		t.Fatalf("WriteAgySessionFile child: %v", err)
	}

	db, err := sql.Open("sqlite", filepath.Join(appDataDir, "conversation_summaries.db"))
	if err != nil {
		t.Fatalf("open summaries db: %v", err)
	}
	if _, err := db.Exec(`UPDATE conversation_summaries SET parent_conversation_id=?, nesting_depth=1 WHERE conversation_id=?`, parentID, childID); err != nil {
		db.Close()
		t.Fatalf("update child summary: %v", err)
	}
	db.Close()

	runner := &trackingFakeRunner{
		execute: func(_ context.Context, plan runtime.CommandPlan, _ runtime.ExecuteOptions) (runtime.CommandResult, error) {
			report := plan.Env[hooks.SessionReportEnv]
			if err := recordSessionStart("agy", report, []byte(fmt.Sprintf(`{"conversationId":%q}`, parentID))); err != nil {
				return runtime.CommandResult{ExitCode: 1}, err
			}
			// Simulate agy firing SessionStart for a subagent without parentConversationId.
			if err := recordSessionStart("agy", report, []byte(fmt.Sprintf(`{"conversationId":%q}`, childID))); err != nil {
				return runtime.CommandResult{ExitCode: 1}, err
			}
			return runtime.CommandResult{ExitCode: 0}, nil
		},
	}
	application := App{
		Runner:   runner,
		Sessions: sessions.Service{HomeDir: home},
		Stdout:   io.Discard,
		Stderr:   io.Discard,
	}
	if _, err := application.executeTrackedSession(context.Background(), runtime.CommandPlan{Agent: "agy", Executable: "agy"}, runtime.ExecuteOptions{Interactive: true}, ""); err != nil {
		t.Fatalf("executeTrackedSession: %v", err)
	}
	closed, ok, err := application.Sessions.LatestClosed()
	if err != nil || !ok {
		t.Fatalf("LatestClosed = (%+v, %v, %v), want ok", closed, ok, err)
	}
	if closed.ID != parentID {
		t.Fatalf("LatestClosed.ID = %q, want parent %q (not subagent %q)", closed.ID, parentID, childID)
	}
}
