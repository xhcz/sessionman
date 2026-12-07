package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xhcz/sessionman/internal/drivers"
	"github.com/xhcz/sessionman/internal/runtime"
	"github.com/xhcz/sessionman/internal/sessions"
)

type fakeResumeRunner struct {
	plans []runtime.CommandPlan
}

func (r *fakeResumeRunner) Execute(_ context.Context, plan runtime.CommandPlan, _ runtime.ExecuteOptions) (runtime.CommandResult, error) {
	r.plans = append(r.plans, plan)
	return runtime.CommandResult{ExitCode: 0}, nil
}

func setupResumeTestEnv(t *testing.T) (home, workspace string, runner *fakeResumeRunner, newApp func() (App, *bytes.Buffer, *bytes.Buffer)) {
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
	isolateAppEnv(t, home)
	t.Setenv("SM_CLI_INSTALL_ROOT", "")
	for _, name := range []string{"claude", "pi"} {
		script := filepath.Join(binDir, name)
		if err := os.WriteFile(script, []byte("#!/bin/sh\necho 1.0.0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	runner = &fakeResumeRunner{}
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

func seedClaudeSession(t *testing.T, home, workspace, sessionID string, turns int) (string, []byte) {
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
	return path, buf.Bytes()
}

func flagValue(args []string, flag string) string {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func listOffloadFiles(t *testing.T, home string) []string {
	t.Helper()
	entries, err := os.ReadDir(offloadHistoryDir(home))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if isOffloadHistoryFilename(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names
}

func TestSessionResumeUsageMentionsTrim(t *testing.T) {
	_, _, _, newApp := setupResumeTestEnv(t)
	application, _, _ := newApp()
	err := application.Run(context.Background(), []string{"session", "resume"})
	if err == nil {
		t.Fatal("expected usage error on missing args")
	}
	if !strings.Contains(err.Error(), "[-t|--trim]") {
		t.Fatalf("usage error %q does not mention [-t|--trim]", err.Error())
	}
}

func TestSessionResumeTrimFlagsAutoOffloadAndRestore(t *testing.T) {
	for _, flag := range []string{"--trim", "-t"} {
		t.Run(flag, func(t *testing.T) {
			home, workspace, runner, newApp := setupResumeTestEnv(t)
			origID := "11111111-2222-4333-8444-555555555555"
			origPath, origBytes := seedClaudeSession(t, home, workspace, origID, 8)

			application, _, _ := newApp()
			if err := application.Run(context.Background(), []string{"session", "resume", "pi", origID, "--source", "claude", flag}); err != nil {
				t.Fatalf("session resume %s: %v", flag, err)
			}

			// Exactly 1 offload-*.yaml written.
			offloads := listOffloadFiles(t, home)
			if len(offloads) != 1 {
				t.Fatalf("offload files = %v, want 1", offloads)
			}

			// Fake runner received the new pi session path token.
			if len(runner.plans) != 1 {
				t.Fatalf("runner calls = %d, want 1", len(runner.plans))
			}
			piSessionPath := flagValue(runner.plans[0].Args, "--session")
			if piSessionPath == "" {
				t.Fatalf("expected --session in plan args %v", runner.plans[0].Args)
			}

			// Read back the imported pi session and verify 11 messages (Head 2 + pointer + Tail 3).
			piSessions, err := application.Sessions.List(sessions.ListOptions{Agent: "pi", All: true})
			if err != nil {
				t.Fatalf("list pi sessions: %v", err)
			}
			if len(piSessions) != 1 {
				t.Fatalf("pi sessions = %d, want 1", len(piSessions))
			}
			imported, err := application.Sessions.Read(piSessions[0])
			if err != nil {
				t.Fatalf("read imported pi session: %v", err)
			}
			if imported.Source != piSessionPath {
				t.Fatalf("imported source = %q, runner token = %q", imported.Source, piSessionPath)
			}
			if len(imported.Messages) != 11 {
				t.Fatalf("trimmed message count = %d, want 11 (head 2 turns + offload pointer + tail 3 turns)", len(imported.Messages))
			}
			if offloadHistoryPath(imported.Messages[4]) == "" {
				t.Fatalf("expected message[4] to be offload pointer, got %+v", imported.Messages[4])
			}

			// Restoring the trimmed session via loadSessionHistory recovers all 8 original turns.
			restored, wasRestored, err := loadSessionHistory(imported)
			if err != nil {
				t.Fatalf("loadSessionHistory: %v", err)
			}
			if !wasRestored {
				t.Fatal("expected loadSessionHistory to report restored=true")
			}
			if turns := sessionTurns(restored.Messages); len(turns) != 8 {
				t.Fatalf("restored turns = %d, want 8", len(turns))
			}
			if len(restored.Messages) != 16 {
				t.Fatalf("restored message count = %d, want 16", len(restored.Messages))
			}
			for i := 1; i <= 8; i++ {
				want := fmt.Sprintf("user prompt turn %d", i)
				got := sessions.MessageText(restored.Messages[(i-1)*2])
				if got != want {
					t.Errorf("turn %d user text = %q, want %q", i, got, want)
				}
			}

			// Original session file remains untouched.
			afterBytes, err := os.ReadFile(origPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(origBytes, afterBytes) {
				t.Fatal("original session file was modified")
			}
		})
	}
}

func TestSessionResumeSameAgentWithoutAndWithTrim(t *testing.T) {
	home, workspace, runner, newApp := setupResumeTestEnv(t)
	origID := "22222222-3333-4444-8555-666666666666"
	seedClaudeSession(t, home, workspace, origID, 8)

	// 1. Same-agent resume WITHOUT --trim reuses original session ID and writes no offload file.
	application, _, _ := newApp()
	if err := application.Run(context.Background(), []string{"session", "resume", "claude", origID, "--source", "claude"}); err != nil {
		t.Fatalf("same-agent resume without --trim: %v", err)
	}
	if len(runner.plans) != 1 {
		t.Fatalf("runner calls = %d, want 1", len(runner.plans))
	}
	if got := flagValue(runner.plans[0].Args, "--resume"); got != origID {
		t.Fatalf("same-agent resume token = %q, want original %q", got, origID)
	}
	if offloads := listOffloadFiles(t, home); len(offloads) != 0 {
		t.Fatalf("expected 0 offload files without --trim, got %v", offloads)
	}

	// 2. Same-agent resume WITH --trim creates offload file and imports a new session ID.
	application2, _, _ := newApp()
	if err := application2.Run(context.Background(), []string{"session", "resume", "claude", origID, "--source", "claude", "--trim"}); err != nil {
		t.Fatalf("same-agent resume with --trim: %v", err)
	}
	if len(runner.plans) != 2 {
		t.Fatalf("runner calls = %d, want 2", len(runner.plans))
	}
	newID := flagValue(runner.plans[1].Args, "--resume")
	if newID == "" || newID == origID {
		t.Fatalf("same-agent --trim token = %q, want new session ID distinct from %q", newID, origID)
	}
	if offloads := listOffloadFiles(t, home); len(offloads) != 1 {
		t.Fatalf("expected 1 offload file with --trim, got %v", offloads)
	}
}

func TestSessionResumeTrimDryRunHasZeroSideEffects(t *testing.T) {
	home, workspace, runner, newApp := setupResumeTestEnv(t)
	origID := "33333333-4444-4555-8666-777777777777"
	seedClaudeSession(t, home, workspace, origID, 8)

	application, stdout, stderr := newApp()
	if err := application.Run(context.Background(), []string{"session", "resume", "pi", origID, "--source", "claude", "--trim", "--dry-run"}); err != nil {
		t.Fatalf("session resume --trim --dry-run: %v", err)
	}

	// Runner was not invoked.
	if len(runner.plans) != 0 {
		t.Fatalf("expected 0 runner calls on dry-run, got %d", len(runner.plans))
	}

	// Stdout contains a valid JSON CommandPlan.
	var plan runtime.CommandPlan
	if err := json.Unmarshal(stdout.Bytes(), &plan); err != nil {
		t.Fatalf("stdout is not valid CommandPlan JSON: %v\nstdout:\n%s", err, stdout.String())
	}
	if plan.Executable != "pi" || flagValue(plan.Args, "--session") == "" {
		t.Fatalf("unexpected dry-run plan: %+v", plan)
	}

	// Stderr emits dry-run offload note.
	wantNote := fmt.Sprintf("dry run: would offload 3 turns to %s", offloadHistoryDir(home))
	if !strings.Contains(stderr.String(), wantNote) {
		t.Fatalf("stderr = %q, want substring %q", stderr.String(), wantNote)
	}

	// Zero offload-*.yaml files created on disk.
	if offloads := listOffloadFiles(t, home); len(offloads) != 0 {
		t.Fatalf("dry-run created offload files: %v", offloads)
	}
	// Zero pi session files created on disk.
	if _, err := os.Stat(filepath.Join(home, ".pi")); !os.IsNotExist(err) {
		t.Fatalf("dry-run created pi directory/files: err=%v", err)
	}
}

func TestSessionResumeJSONWithoutDryRunFailsWithoutSideEffects(t *testing.T) {
	home, workspace, runner, newApp := setupResumeTestEnv(t)
	origID := "44444444-5555-4666-8777-888888888888"
	seedClaudeSession(t, home, workspace, origID, 8)

	application, _, _ := newApp()
	err := application.Run(context.Background(), []string{"--json", "session", "resume", "pi", origID, "--source", "claude", "--trim"})
	if err == nil {
		t.Fatal("expected error for --json session resume without --dry-run")
	}
	if !strings.Contains(err.Error(), "only supported for session resume with --dry-run") {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(runner.plans) != 0 {
		t.Fatalf("expected 0 runner calls, got %d", len(runner.plans))
	}
	if offloads := listOffloadFiles(t, home); len(offloads) != 0 {
		t.Fatalf("rejected --json resume created offload files: %v", offloads)
	}
	if _, err := os.Stat(filepath.Join(home, ".pi")); !os.IsNotExist(err) {
		t.Fatalf("rejected --json resume created pi directory/files: err=%v", err)
	}
}
