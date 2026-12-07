package subagents

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/offload"
	"github.com/xhcz/sessionman/internal/presets"
	"github.com/xhcz/sessionman/internal/runtime"
	"github.com/xhcz/sessionman/internal/sessions"
)

// fakeTurnScript controls what a fake headless agent emits for a single turn.
type fakeTurnScript struct {
	reply        string
	usageTokens  int
	liveUsage    bool // if true, emit per-step assistant usage (claude) before result
	resultTokens int  // optional distinct cumulative result usage (claude)
	blockCh      chan struct{}
	onStart      func()
}

type fakeStreamRunner struct {
	mu          sync.Mutex
	plans       []runtime.CommandPlan
	turnIndex   int
	turns       []fakeTurnScript
	claudeHome  string
	initialUUID string
	piModel     string
}

func (r *fakeStreamRunner) Execute(context.Context, runtime.CommandPlan, runtime.ExecuteOptions) (runtime.CommandResult, error) {
	return runtime.CommandResult{}, nil
}

func (r *fakeStreamRunner) ExecuteJSONRPC(context.Context, runtime.CommandPlan, []json.RawMessage, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`{"id":2,"result":{"config":{"model_provider":"openai"}}}`), nil
}

func (r *fakeStreamRunner) nextTurn() fakeTurnScript {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.turnIndex >= len(r.turns) {
		return fakeTurnScript{reply: fmt.Sprintf("reply-%d", r.turnIndex+1), usageTokens: 1000}
	}
	sc := r.turns[r.turnIndex]
	r.turnIndex++
	return sc
}

func (r *fakeStreamRunner) recordedPlans() []runtime.CommandPlan {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]runtime.CommandPlan(nil), r.plans...)
}

func (r *fakeStreamRunner) StartStream(plan runtime.CommandPlan) (*runtime.Stream, error) {
	r.mu.Lock()
	r.plans = append(r.plans, plan)
	r.mu.Unlock()

	switch plan.Agent {
	case "pi":
		return r.startFakePi(plan), nil
	case "claude":
		return r.startFakeClaude(plan), nil
	default:
		return nil, fmt.Errorf("fakeStreamRunner: unsupported agent %q", plan.Agent)
	}
}

func flagValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func (r *fakeStreamRunner) startFakePi(plan runtime.CommandPlan) *runtime.Stream {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan struct{})
	sessionPath := flagValue(plan.Args, "--session")
	provider, model, _ := strings.Cut(r.piModel, "/")

	// Determine session ID from existing Pi JSONL header if present, else generate one.
	sessionID := "pi-sess-1"
	if data, err := os.ReadFile(sessionPath); err == nil {
		if firstLine, _, _ := strings.Cut(string(data), "\n"); firstLine != "" {
			var hdr struct {
				Type string `json:"type"`
				ID   string `json:"id"`
			}
			if json.Unmarshal([]byte(firstLine), &hdr) == nil && hdr.Type == "session" && hdr.ID != "" {
				sessionID = hdr.ID
			}
		}
	}

	writeJSON := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = outW.Write(append(b, '\n'))
	}
	appendSessionRecord := func(rec map[string]any) {
		if sessionPath == "" {
			return
		}
		_ = os.MkdirAll(filepath.Dir(sessionPath), 0o700)
		f, err := os.OpenFile(sessionPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		defer f.Close()
		b, _ := json.Marshal(rec)
		_, _ = f.Write(append(b, '\n'))
	}
	ensureHeader := func() {
		if sessionPath == "" {
			return
		}
		if info, err := os.Stat(sessionPath); err == nil && info.Size() > 0 {
			return
		}
		appendSessionRecord(map[string]any{
			"type":      "session",
			"version":   3,
			"id":        sessionID,
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
			"cwd":       plan.Cwd,
		})
	}

	go func() {
		defer close(done)
		defer outW.Close()
		scanner := bufio.NewScanner(inR)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		msgSeq := 0
		var lastRecordID string
		for scanner.Scan() {
			var req struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			}
			if json.Unmarshal(scanner.Bytes(), &req) != nil || req.Type != "prompt" {
				continue
			}
			sc := r.nextTurn()
			if sc.onStart != nil {
				sc.onStart()
			}
			writeJSON(map[string]any{
				"type":    "response",
				"command": "prompt",
				"success": true,
				"data":    map[string]any{"disposition": "started"},
			})
			writeJSON(map[string]any{"type": "session", "id": sessionID})
			if sc.blockCh != nil {
				<-sc.blockCh
			}
			ensureHeader()
			msgSeq++
			uID := fmt.Sprintf("u-%s-%d", sessionID, msgSeq)
			appendSessionRecord(map[string]any{
				"type":      "message",
				"id":        uID,
				"parentId":  lastRecordID,
				"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
				"message": map[string]any{
					"role":    "user",
					"content": []map[string]any{{"type": "text", "text": req.Message}},
				},
			})
			lastRecordID = uID
			msgSeq++
			aID := fmt.Sprintf("a-%s-%d", sessionID, msgSeq)
			reply := sc.reply
			if reply == "" {
				reply = "ok"
			}
			appendSessionRecord(map[string]any{
				"type":      "message",
				"id":        aID,
				"parentId":  lastRecordID,
				"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
				"message": map[string]any{
					"role":       "assistant",
					"provider":   provider,
					"model":      model,
					"stopReason": "stop",
					"content":    []map[string]any{{"type": "text", "text": reply}},
				},
			})
			lastRecordID = aID

			usage := map[string]any{
				"input":       sc.usageTokens - 100,
				"output":      100,
				"totalTokens": sc.usageTokens,
			}
			if sc.usageTokens <= 0 {
				usage = nil
			}
			msgObj := map[string]any{
				"role":       "assistant",
				"provider":   provider,
				"model":      model,
				"stopReason": "stop",
				"content":    []map[string]any{{"type": "text", "text": reply}},
			}
			if usage != nil {
				msgObj["usage"] = usage
			}
			writeJSON(map[string]any{"type": "message_end", "message": msgObj})
			writeJSON(map[string]any{"type": "agent_end"})
			writeJSON(map[string]any{"type": "agent_settled"})
		}
	}()

	return runtime.NewPipeStream(
		inW,
		outR,
		func() string { return "" },
		func() { _ = inW.Close(); _ = inR.Close() },
		func() error { <-done; return nil },
	)
}

func (r *fakeStreamRunner) startFakeClaude(plan runtime.CommandPlan) *runtime.Stream {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan struct{})

	sessionID := flagValue(plan.Args, "--resume")
	if sessionID == "" {
		sessionID = r.initialUUID
		if sessionID == "" {
			sessionID = "11111111-1111-4111-8111-111111111111"
		}
	}
	projectsDir := filepath.Join(r.claudeHome, ".claude", "projects")
	if cfgDir := plan.Env["CLAUDE_CONFIG_DIR"]; cfgDir != "" {
		projectsDir = filepath.Join(cfgDir, "projects")
	} else if cfgDir := os.Getenv("CLAUDE_CONFIG_DIR"); cfgDir != "" {
		projectsDir = filepath.Join(cfgDir, "projects")
	}
	sessionPath := filepath.Join(projectsDir, strings.ReplaceAll(plan.Cwd, "/", "-"), sessionID+".jsonl")

	writeJSON := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = outW.Write(append(b, '\n'))
	}
	appendRecord := func(rec map[string]any) {
		_ = os.MkdirAll(filepath.Dir(sessionPath), 0o700)
		f, err := os.OpenFile(sessionPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		defer f.Close()
		b, _ := json.Marshal(rec)
		_, _ = f.Write(append(b, '\n'))
	}

	go func() {
		defer close(done)
		defer outW.Close()
		scanner := bufio.NewScanner(inR)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		msgSeq := 0
		var lastUUID string
		for scanner.Scan() {
			var req struct {
				Type    string `json:"type"`
				Message struct {
					Role    string `json:"role"`
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(scanner.Bytes(), &req) != nil || req.Type != "user" {
				continue
			}
			var parts []string
			for _, c := range req.Message.Content {
				if c.Text != "" {
					parts = append(parts, c.Text)
				}
			}
			promptText := strings.Join(parts, "\n")
			sc := r.nextTurn()
			if sc.onStart != nil {
				sc.onStart()
			}
			writeJSON(map[string]any{
				"type":       "system",
				"subtype":    "init",
				"session_id": sessionID,
			})
			if sc.blockCh != nil {
				<-sc.blockCh
			}
			reply := sc.reply
			if reply == "" {
				reply = "ok"
			}
			msgSeq++
			uUUID := fmt.Sprintf("u-%s-%d", sessionID, msgSeq)
			appendRecord(map[string]any{
				"type":       "user",
				"uuid":       uUUID,
				"parentUuid": lastUUID,
				"sessionId":  sessionID,
				"cwd":        plan.Cwd,
				"timestamp":  time.Now().UTC().Format(time.RFC3339Nano),
				"message": map[string]any{
					"role":    "user",
					"content": promptText,
				},
			})
			lastUUID = uUUID
			msgSeq++
			aUUID := fmt.Sprintf("a-%s-%d", sessionID, msgSeq)
			appendRecord(map[string]any{
				"type":       "assistant",
				"uuid":       aUUID,
				"parentUuid": lastUUID,
				"sessionId":  sessionID,
				"cwd":        plan.Cwd,
				"timestamp":  time.Now().UTC().Format(time.RFC3339Nano),
				"message": map[string]any{
					"role":    "assistant",
					"model":   "sonnet",
					"content": []map[string]any{{"type": "text", "text": reply}},
				},
			})
			lastUUID = aUUID

			if sc.liveUsage && sc.usageTokens > 0 {
				writeJSON(map[string]any{
					"type": "assistant",
					"message": map[string]any{
						"role": "assistant",
						"usage": map[string]any{
							"input_tokens":                1000,
							"cache_creation_input_tokens": 500,
							"cache_read_input_tokens":     sc.usageTokens - 1600,
							"output_tokens":               100,
						},
					},
				})
			}
			resTokens := sc.resultTokens
			if resTokens == 0 {
				resTokens = sc.usageTokens
			}
			resUsage := map[string]any(nil)
			if resTokens > 0 {
				resUsage = map[string]any{
					"input_tokens":  resTokens - 100,
					"output_tokens": 100,
				}
			}
			resultEv := map[string]any{
				"type":     "result",
				"subtype":  "success",
				"is_error": false,
				"result":   reply,
			}
			if resUsage != nil {
				resultEv["usage"] = resUsage
			}
			writeJSON(resultEv)
		}
	}()

	return runtime.NewPipeStream(
		inW,
		outR,
		func() string { return "" },
		func() { _ = inW.Close(); _ = inR.Close() },
		func() error { <-done; return nil },
	)
}

type testEnv struct {
	home    string
	cwd     string
	server  *Server
	runner  *fakeStreamRunner
	daemons []*Daemon
	mu      sync.Mutex
	linger  time.Duration
}

func newTestEnv(t *testing.T, preset presets.Preset, turns []fakeTurnScript, linger time.Duration) *testEnv {
	t.Helper()
	home := t.TempDir()
	cwd := t.TempDir()
	binDir := t.TempDir()
	for _, bin := range []string{"pi", "claude", "codex", "agy"} {
		if err := os.WriteFile(filepath.Join(binDir, bin), []byte("#!/bin/sh\necho 1.0.0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("SM_SUBAGENT_HOME", home)
	t.Setenv("SM_CONFIG_DIR", "")
	t.Setenv("SM_SESSION_DIR", "")
	t.Setenv("SM_AGENTS_DIR", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SM_CLI_INSTALL_ROOT", "")
	_ = nativedirs.ApplyToProcess(nativedirs.Dirs{})

	noUnified := false
	if preset.UnifiedConfig == nil {
		preset.UnifiedConfig = &noUnified
	}
	if err := presets.Create(home, preset); err != nil {
		t.Fatalf("presets.Create: %v", err)
	}

	runner := &fakeStreamRunner{
		turns:      turns,
		claudeHome: home,
		piModel:    preset.Model,
	}
	env := &testEnv{
		home:   home,
		cwd:    cwd,
		runner: runner,
		linger: linger,
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		Home:         home,
		Cwd:          cwd,
		Runner:       runner,
		ctx:          ctx,
		agents:       map[string]*ExternalSubagentState{},
		names:        map[string]string{},
		connectionID: "connection-test",
		ownerID:      "owner-test",
		ownerPID:     os.Getpid(),
	}
	s.SpawnDaemon = func(dir string) error {
		d := &Daemon{
			Home:   home,
			Dir:    dir,
			Runner: runner,
			Linger: env.linger,
		}
		env.mu.Lock()
		env.daemons = append(env.daemons, d)
		env.mu.Unlock()
		go func() {
			_ = RunDaemon(d)
		}()
		return nil
	}
	env.server = s
	t.Cleanup(func() {
		cancel()
		env.mu.Lock()
		daemons := append([]*Daemon(nil), env.daemons...)
		env.mu.Unlock()
		for _, d := range daemons {
			d.shutdown()
		}
	})
	return env
}

func readAllEvents(dir string) []*Event {
	var out []*Event
	after := 0
	for {
		ev, err := NextEvent(dir, after)
		if err != nil || ev == nil {
			return out
		}
		out = append(out, ev)
		after = ev.Seq
	}
}

func systemMessages(events []*Event) []*Event {
	var out []*Event
	for _, ev := range events {
		if ev.Kind == "message" && ev.Source == "system" {
			out = append(out, ev)
		}
	}
	return out
}

func waitForReports(t *testing.T, dir string, want int) []*Event {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var reports []*Event
		for _, ev := range readAllEvents(dir) {
			if ev.Kind == "report" {
				reports = append(reports, ev)
			}
		}
		if len(reports) >= want {
			return reports
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d reports in %s (got events: %+v)", want, dir, readAllEvents(dir))
	return nil
}

func waitForDaemonStopped(t *testing.T, socket string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := controlCall(socket, controlRequest{Op: "status"}); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for daemon at %s to stop", socket)
}

func TestContextNotificationsSteppedColdRestartAndPiTrim(t *testing.T) {
	preset := presets.Preset{
		Name:        "pi-worker",
		Description: "Pi worker for context notification and trim test",
		Agent:       "pi",
		Model:       "openai-codex/gpt-5.6-luna",
	}
	turns := []fakeTurnScript{
		{reply: "r1", usageTokens: 25000}, // Turn 1: hits 100% (step 1) -> notify
		{reply: "r2", usageTokens: 27000}, // Turn 2: still step 1 -> no notify
		{reply: "r3", usageTokens: 30000}, // Turn 3: hits 120% (step 2) -> notify
		{reply: "r4", usageTokens: 35000}, // Turn 4: hits 140% (step 3) -> notify
		{reply: "r5", usageTokens: 36000}, // Turn 5 (after cold restart): still step 3 -> no notify
		{reply: "r6", usageTokens: 40000}, // Turn 6: hits 160% (step 4) -> notify
		{reply: "r7", usageTokens: 25000}, // Turn 7 (after trim): reset -> hits 100% (step 1) again -> notify!
	}
	env := newTestEnv(t, preset, turns, 5*time.Second)

	// Start turn 1 in foreground.
	bgFalse := false
	startArgs, _ := json.Marshal(ExternalSubagentInput{
		Description: "test task",
		Prompt:      "turn 1 prompt",
		Model:       "pi-worker",
		Name:        "worker",
		Background:  &bgFalse,
	})
	startOut, err := env.server.call("StartExternalSubagent", startArgs)
	if err != nil {
		t.Fatalf("StartExternalSubagent: %v", err)
	}
	if !strings.Contains(startOut, "TrimExternalSubagent") {
		t.Fatalf("expected over-threshold context warning in foreground report: %s", startOut)
	}

	a, err := env.server.target("worker")
	if err != nil {
		t.Fatalf("target worker: %v", err)
	}

	sendTurn := func(msg string, wantReports int) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"to": "worker", "message": msg})
		if _, err := env.server.call("SendExternalSubagentMessage", raw); err != nil {
			t.Fatalf("SendExternalSubagentMessage(%q): %v", msg, err)
		}
		waitForReports(t, a.Dir, wantReports)
	}

	// After turn 1 (25000): 1 system notice (100%).
	notices := systemMessages(readAllEvents(a.Dir))
	if len(notices) != 1 || !strings.Contains(notices[0].Message, "100% milestone") {
		t.Fatalf("after turn 1: got %d notices (%+v), want 1 with 100%% milestone", len(notices), notices)
	}

	// Turn 2 (27000): still in [100%, 120%), must NOT re-fire.
	sendTurn("turn 2 prompt", 2)
	notices = systemMessages(readAllEvents(a.Dir))
	if len(notices) != 1 {
		t.Fatalf("after turn 2 (27000): expected still 1 notice, got %d", len(notices))
	}

	// Turn 3 (30000): 120% milestone -> fires 2nd notice.
	sendTurn("turn 3 prompt", 3)
	notices = systemMessages(readAllEvents(a.Dir))
	if len(notices) != 2 || !strings.Contains(notices[1].Message, "120% milestone") {
		t.Fatalf("after turn 3 (30000): got %d notices, want 2 with 120%% milestone", len(notices))
	}

	// Turn 4 (35000): 140% milestone -> fires 3rd notice.
	sendTurn("turn 4 prompt", 4)
	notices = systemMessages(readAllEvents(a.Dir))
	if len(notices) != 3 || !strings.Contains(notices[2].Message, "140% milestone") {
		t.Fatalf("after turn 4 (35000): got %d notices, want 3 with 140%% milestone", len(notices))
	}

	// Verify ListExternalSubagentSessions reports context tokens and over-threshold trim hint.
	listOut, err := env.server.call("ListExternalSubagentSessions", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("ListExternalSubagentSessions: %v", err)
	}
	if !strings.Contains(listOut, "Context tokens: 35000 / 25000 optimal (140%)") || !strings.Contains(listOut, "TrimExternalSubagent") {
		t.Fatalf("ListExternalSubagentSessions missing expected context status:\n%s", listOut)
	}

	// Simulate cold daemon exit (linger expiry) and verify meta.json persisted watermark.
	metaBeforeCold, err := ReadMeta(a.Dir)
	if err != nil {
		t.Fatalf("ReadMeta: %v", err)
	}
	if metaBeforeCold.ContextTokens != 35000 || metaBeforeCold.ContextNotifiedStep != 3 {
		t.Fatalf("meta before cold restart = {tokens:%d step:%d}, want {35000, 3}", metaBeforeCold.ContextTokens, metaBeforeCold.ContextNotifiedStep)
	}
	env.mu.Lock()
	env.daemons[0].shutdown()
	env.mu.Unlock()
	waitForDaemonStopped(t, a.Socket)

	// Verify ListExternalSubagentSessions on a COLD (lingered-out) daemon still
	// reads ContextTokens from meta.json and displays the over-threshold trim hint.
	coldListOut, err := env.server.call("ListExternalSubagentSessions", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("ListExternalSubagentSessions (cold daemon): %v", err)
	}
	if !strings.Contains(coldListOut, "Context tokens: 35000 / 25000 optimal (140%)") || !strings.Contains(coldListOut, "TrimExternalSubagent") {
		t.Fatalf("cold ListExternalSubagentSessions missing expected context status:\n%s", coldListOut)
	}

	// Turn 5 (36000) on cold-resumed daemon: watermark=3 survived restart -> must NOT re-fire!
	sendTurn("turn 5 prompt", 5)
	notices = systemMessages(readAllEvents(a.Dir))
	if len(notices) != 3 {
		t.Fatalf("after cold restart turn 5 (36000): expected still 3 notices, got %d", len(notices))
	}

	// Turn 6 (40000): crosses 160% (step 4) -> fires 4th notice.
	sendTurn("turn 6 prompt", 6)
	notices = systemMessages(readAllEvents(a.Dir))
	if len(notices) != 4 || !strings.Contains(notices[3].Message, "160% milestone") {
		t.Fatalf("after turn 6 (40000): got %d notices, want 4 with 160%% milestone", len(notices))
	}

	// Now we have 6 user turns: TrimExternalSubagent should offload 1 middle turn!
	metaBeforeTrim, err := ReadMeta(a.Dir)
	if err != nil {
		t.Fatalf("ReadMeta before trim: %v", err)
	}
	trimOut, err := env.server.call("TrimExternalSubagent", json.RawMessage(`{"task_id":"worker"}`))
	if err != nil {
		t.Fatalf("TrimExternalSubagent: %v", err)
	}
	if !strings.Contains(trimOut, "trimmed successfully") || !strings.Contains(trimOut, "offloaded 1 middle turns") {
		t.Fatalf("unexpected TrimExternalSubagent output:\n%s", trimOut)
	}

	metaAfterTrim, err := ReadMeta(a.Dir)
	if err != nil {
		t.Fatalf("ReadMeta after trim: %v", err)
	}
	if metaAfterTrim.Session == metaBeforeTrim.Session || metaAfterTrim.NativeID == metaBeforeTrim.NativeID {
		t.Fatalf("expected new Pi session path & native ID after trim: before=(%q,%q) after=(%q,%q)",
			metaBeforeTrim.Session, metaBeforeTrim.NativeID, metaAfterTrim.Session, metaAfterTrim.NativeID)
	}
	wantPrefix := filepath.Join(env.home, ".local", "state", "sessionman", "subagents", a.ID, "session-"+metaAfterTrim.NativeID+".jsonl")
	if metaAfterTrim.Session != wantPrefix {
		t.Fatalf("trimmed Pi session path = %q, want %q", metaAfterTrim.Session, wantPrefix)
	}
	if metaAfterTrim.ContextTokens != 0 || metaAfterTrim.ContextNotifiedStep != 0 {
		t.Fatalf("expected context counters reset after trim, got tokens=%d step=%d", metaAfterTrim.ContextTokens, metaAfterTrim.ContextNotifiedStep)
	}

	// Parse trimmed Pi session and verify turn 0 still has [sm:subagent] and offload pointer exists.
	trimmedDetail, err := sessions.ParseNativeSessionFile("pi", metaAfterTrim.Session)
	if err != nil {
		t.Fatalf("ParseNativeSessionFile(trimmed pi): %v", err)
	}
	if !trimmedDetail.IsSubagent {
		t.Fatalf("expected trimmed session to preserve IsSubagent via [sm:subagent] on turn 0")
	}
	foundPointer := false
	for _, msg := range trimmedDetail.Messages {
		if path, ok := offload.HistoryPath(msg); ok {
			foundPointer = true
			if _, statErr := os.Stat(path); statErr != nil {
				t.Fatalf("offload YAML file missing at %s: %v", path, statErr)
			}
		}
	}
	if !foundPointer {
		t.Fatalf("expected offload history pointer message in trimmed Pi transcript")
	}

	// Turn 7 (25000) resumes the NEW trimmed Pi session and re-triggers 100% milestone!
	sendTurn("turn 7 prompt", 7)
	plans := env.runner.recordedPlans()
	lastPlan := plans[len(plans)-1]
	if gotSess := flagValue(lastPlan.Args, "--session"); gotSess != metaAfterTrim.Session {
		t.Fatalf("resumed Pi process got --session %q, want trimmed %q", gotSess, metaAfterTrim.Session)
	}
	notices = systemMessages(readAllEvents(a.Dir))
	if len(notices) != 5 || !strings.Contains(notices[4].Message, "100% milestone") {
		t.Fatalf("after post-trim turn 7 (25000): got %d notices, want 5 with fresh 100%% milestone", len(notices))
	}
}

func TestTrimClaudeSessionEndToEnd(t *testing.T) {
	preset := presets.Preset{
		Name:        "claude-worker",
		Description: "Claude worker for trim test",
		Agent:       "claude",
		Model:       "sonnet",
	}
	// Note: liveUsage=true with resultTokens=99999 verifies Claude uses per-step
	// assistant usage (26000) rather than cumulative result usage (99999)!
	turns := []fakeTurnScript{
		{reply: "c1", usageTokens: 5000, liveUsage: true, resultTokens: 12000},
		{reply: "c2", usageTokens: 10000, liveUsage: true, resultTokens: 24000},
		{reply: "c3", usageTokens: 15000, liveUsage: true, resultTokens: 36000},
		{reply: "c4", usageTokens: 20000, liveUsage: true, resultTokens: 48000},
		{reply: "c5", usageTokens: 24000, liveUsage: true, resultTokens: 60000},
		{reply: "c6", usageTokens: 26000, liveUsage: true, resultTokens: 99999},
		{reply: "c7", usageTokens: 4000, liveUsage: true, resultTokens: 4000},
	}
	env := newTestEnv(t, preset, turns, 5*time.Second)

	bgFalse := false
	startArgs, _ := json.Marshal(ExternalSubagentInput{
		Description: "claude task",
		Prompt:      "claude turn 1",
		Model:       "claude-worker",
		Name:        "cw",
		Background:  &bgFalse,
	})
	if _, err := env.server.call("StartExternalSubagent", startArgs); err != nil {
		t.Fatalf("StartExternalSubagent: %v", err)
	}
	a, err := env.server.target("cw")
	if err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 6; i++ {
		raw, _ := json.Marshal(map[string]any{"to": "cw", "message": fmt.Sprintf("claude turn %d", i)})
		if _, err := env.server.call("SendExternalSubagentMessage", raw); err != nil {
			t.Fatalf("send turn %d: %v", i, err)
		}
		waitForReports(t, a.Dir, i)
	}

	// Verify per-step assistant usage (26000) was tracked, NOT cumulative resultTokens (99999).
	metaBefore, err := ReadMeta(a.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if metaBefore.ContextTokens != 26000 {
		t.Fatalf("claude context_tokens = %d, want 26000 (per-step assistant usage, not cumulative 99999)", metaBefore.ContextTokens)
	}

	trimOut, err := env.server.call("TrimExternalSubagent", json.RawMessage(`{"task_id":"cw"}`))
	if err != nil {
		t.Fatalf("TrimExternalSubagent(claude): %v", err)
	}
	if !strings.Contains(trimOut, "trimmed successfully") {
		t.Fatalf("unexpected claude trim output:\n%s", trimOut)
	}

	metaAfter, err := ReadMeta(a.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if metaAfter.Session == "" || metaAfter.Session == metaBefore.Session {
		t.Fatalf("expected new Claude session UUID after trim: before=%q after=%q", metaBefore.Session, metaAfter.Session)
	}
	if metaAfter.ContextTokens != 0 || metaAfter.ContextNotifiedStep != 0 {
		t.Fatalf("expected reset counters after Claude trim: %+v", metaAfter)
	}
	newFile := filepath.Join(env.home, ".claude", "projects", strings.ReplaceAll(env.cwd, "/", "-"), metaAfter.Session+".jsonl")
	trimmedDetail, err := sessions.ParseNativeSessionFile("claude", newFile)
	if err != nil {
		t.Fatalf("ParseNativeSessionFile(trimmed claude): %v", err)
	}
	if !trimmedDetail.IsSubagent {
		t.Fatalf("expected trimmed Claude session to retain [sm:subagent] marker on turn 0")
	}

	// Resume trimmed Claude session with turn 7.
	raw, _ := json.Marshal(map[string]any{"to": "cw", "message": "claude turn 7"})
	if _, err := env.server.call("SendExternalSubagentMessage", raw); err != nil {
		t.Fatalf("send post-trim turn 7: %v", err)
	}
	waitForReports(t, a.Dir, 7)

	plans := env.runner.recordedPlans()
	lastPlan := plans[len(plans)-1]
	if gotResume := flagValue(lastPlan.Args, "--resume"); gotResume != metaAfter.Session {
		t.Fatalf("resumed Claude process got --resume %q, want %q", gotResume, metaAfter.Session)
	}
}

func TestTrimTooFewTurnsIsNonDestructive(t *testing.T) {
	preset := presets.Preset{
		Name:        "pi-short",
		Description: "Pi short session",
		Agent:       "pi",
		Model:       "openai-codex/gpt-5.6-luna",
	}
	turns := []fakeTurnScript{
		{reply: "r1", usageTokens: 10000},
		{reply: "r2", usageTokens: 20000},
		{reply: "r3", usageTokens: 30000},
	}
	env := newTestEnv(t, preset, turns, 5*time.Second)

	bgFalse := false
	startArgs, _ := json.Marshal(ExternalSubagentInput{
		Description: "short task",
		Prompt:      "turn 1",
		Model:       "pi-short",
		Name:        "shorty",
		Background:  &bgFalse,
	})
	if _, err := env.server.call("StartExternalSubagent", startArgs); err != nil {
		t.Fatal(err)
	}
	a, _ := env.server.target("shorty")
	for i := 2; i <= 3; i++ {
		raw, _ := json.Marshal(map[string]any{"to": "shorty", "message": fmt.Sprintf("turn %d", i)})
		if _, err := env.server.call("SendExternalSubagentMessage", raw); err != nil {
			t.Fatal(err)
		}
		waitForReports(t, a.Dir, i)
	}

	metaBefore, err := ReadMeta(a.Dir)
	if err != nil {
		t.Fatal(err)
	}
	trimOut, err := env.server.call("TrimExternalSubagent", json.RawMessage(`{"task_id":"shorty"}`))
	if err != nil {
		t.Fatalf("TrimExternalSubagent with 3 turns should return notice, got err: %v", err)
	}
	if !strings.Contains(trimOut, "was not trimmed") || !strings.Contains(trimOut, "3 user turns") {
		t.Fatalf("unexpected non-destructive trim output:\n%s", trimOut)
	}

	metaAfter, err := ReadMeta(a.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if metaAfter.Session != metaBefore.Session || metaAfter.NativeID != metaBefore.NativeID {
		t.Fatalf("session changed on non-destructive trim: before=%+v after=%+v", metaBefore, metaAfter)
	}
	if metaAfter.ContextTokens != 30000 || metaAfter.ContextNotifiedStep != 2 {
		t.Fatalf("context counters mutated on non-destructive trim: tokens=%d step=%d, want 30000/2",
			metaAfter.ContextTokens, metaAfter.ContextNotifiedStep)
	}
}

func TestTrimRejectedWhileRunning(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	preset := presets.Preset{
		Name:        "pi-busy",
		Description: "Pi busy test",
		Agent:       "pi",
		Model:       "openai-codex/gpt-5.6-luna",
	}
	turns := []fakeTurnScript{
		{
			reply:       "slow-done",
			usageTokens: 5000,
			blockCh:     release,
			onStart:     func() { close(started) },
		},
	}
	env := newTestEnv(t, preset, turns, 5*time.Second)

	bgTrue := true
	startArgs, _ := json.Marshal(ExternalSubagentInput{
		Description: "busy task",
		Prompt:      "take a while",
		Model:       "pi-busy",
		Name:        "busy",
		Background:  &bgTrue,
	})
	if _, err := env.server.call("StartExternalSubagent", startArgs); err != nil {
		t.Fatal(err)
	}
	<-started

	_, err := env.server.call("TrimExternalSubagent", json.RawMessage(`{"task_id":"busy"}`))
	if err == nil || !strings.Contains(err.Error(), "currently running") {
		close(release)
		t.Fatalf("expected busy error from TrimExternalSubagent while running, got: %v", err)
	}

	close(release)
	a, _ := env.server.target("busy")
	waitForReports(t, a.Dir, 1)
}

func TestCustomAndDisabledOptimalContextTokens(t *testing.T) {
	t.Run("custom 10000 threshold notifies at 10K 12K 14K", func(t *testing.T) {
		custom := 10000
		preset := presets.Preset{
			Name:                 "pi-custom",
			Description:          "Custom 10k threshold",
			Agent:                "pi",
			Model:                "openai-codex/gpt-5.6-luna",
			OptimalContextTokens: &custom,
		}
		turns := []fakeTurnScript{
			{reply: "t1", usageTokens: 10000}, // 100% -> notify
			{reply: "t2", usageTokens: 11500}, // still < 120% -> no notify
			{reply: "t3", usageTokens: 12000}, // 120% -> notify
			{reply: "t4", usageTokens: 14000}, // 140% -> notify
		}
		env := newTestEnv(t, preset, turns, 5*time.Second)
		bgFalse := false
		startArgs, _ := json.Marshal(ExternalSubagentInput{
			Description: "custom threshold",
			Prompt:      "turn 1",
			Model:       "pi-custom",
			Name:        "c10k",
			Background:  &bgFalse,
		})
		if _, err := env.server.call("StartExternalSubagent", startArgs); err != nil {
			t.Fatal(err)
		}
		a, _ := env.server.target("c10k")
		for i := 2; i <= 4; i++ {
			raw, _ := json.Marshal(map[string]any{"to": "c10k", "message": fmt.Sprintf("turn %d", i)})
			if _, err := env.server.call("SendExternalSubagentMessage", raw); err != nil {
				t.Fatal(err)
			}
			waitForReports(t, a.Dir, i)
		}
		notices := systemMessages(readAllEvents(a.Dir))
		if len(notices) != 3 {
			t.Fatalf("expected 3 notices (100%%, 120%%, 140%%), got %d: %+v", len(notices), notices)
		}
		for i, want := range []string{"100% milestone", "120% milestone", "140% milestone"} {
			if !strings.Contains(notices[i].Message, want) {
				t.Fatalf("notice[%d] = %q, want %q", i, notices[i].Message, want)
			}
		}
	})

	t.Run("disabled 0 threshold never notifies", func(t *testing.T) {
		disabled := 0
		preset := presets.Preset{
			Name:                 "pi-disabled",
			Description:          "Disabled threshold",
			Agent:                "pi",
			Model:                "openai-codex/gpt-5.6-luna",
			OptimalContextTokens: &disabled,
		}
		turns := []fakeTurnScript{
			{reply: "t1", usageTokens: 100000},
		}
		env := newTestEnv(t, preset, turns, 5*time.Second)
		bgFalse := false
		startArgs, _ := json.Marshal(ExternalSubagentInput{
			Description: "disabled threshold",
			Prompt:      "turn 1",
			Model:       "pi-disabled",
			Name:        "c0",
			Background:  &bgFalse,
		})
		out, err := env.server.call("StartExternalSubagent", startArgs)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "Context warning:") {
			t.Fatalf("disabled threshold should not emit context warning: %s", out)
		}
		a, _ := env.server.target("c0")
		if notices := systemMessages(readAllEvents(a.Dir)); len(notices) != 0 {
			t.Fatalf("disabled threshold should never emit system notices, got %d: %+v", len(notices), notices)
		}
	})
}

func TestServerToolsAndClaudeAllowedToolsIncludeTrim(t *testing.T) {
	home := t.TempDir()
	s := &Server{Home: home, Cwd: t.TempDir()}
	res, ok := s.tools().(map[string]any)
	if !ok {
		t.Fatalf("tools() returned unexpected type %T", s.tools())
	}
	rawTools, _ := res["tools"].([]any)
	var names []string
	for _, item := range rawTools {
		m, _ := item.(map[string]any)
		names = append(names, fmt.Sprint(m["name"]))
	}
	want := []string{
		"StartExternalSubagent",
		"SendExternalSubagentMessage",
		"StopExternalSubagent",
		"ListExternalSubagentSessions",
		"TrimExternalSubagent",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("tools() names = %v, want %v", names, want)
	}

	plan, err := agentparams.Build("claude", agentparams.Stream, agentparams.Request{
		Model: "sonnet",
		Mode:  agentparams.ModeYolo,
		MCP: agentparams.MCPConfig{
			Servers: map[string]agentparams.MCPServer{
				"sessionman": {Command: "sm", Args: []string{"mcp", "serve"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("agentparams.Build(claude, Stream): %v", err)
	}
	if !slices.Contains(plan.Args, "mcp__sessionman__TrimExternalSubagent") {
		t.Fatalf("claude Stream args missing mcp__sessionman__TrimExternalSubagent: %v", plan.Args)
	}
}

func makeSixTurnSubagentSession(provider, workspace string) sessions.Session {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var msgs []sessions.Message
	prev := ""
	for i := 1; i <= 6; i++ {
		uText := fmt.Sprintf("user turn %d", i)
		if i == 1 {
			uText = sessions.SubagentMarker + "\n" + uText
		}
		uID := fmt.Sprintf("u-%d", i)
		msgs = append(msgs, sessions.Message{
			ID:        uID,
			ParentID:  prev,
			Role:      "user",
			Content:   []sessions.ContentBlock{{Type: "text", Text: uText}},
			Timestamp: now.Add(time.Duration(2*i-1) * time.Second).Format(time.RFC3339Nano),
		})
		prev = uID
		aID := fmt.Sprintf("a-%d", i)
		msgs = append(msgs, sessions.Message{
			ID:        aID,
			ParentID:  prev,
			Role:      "assistant",
			Content:   []sessions.ContentBlock{{Type: "text", Text: fmt.Sprintf("assistant reply %d", i)}},
			Timestamp: now.Add(time.Duration(2*i) * time.Second).Format(time.RFC3339Nano),
		})
		prev = aID
	}
	return sessions.Session{
		Provider:     provider,
		Workspace:    workspace,
		StartedAt:    now.Format(time.RFC3339Nano),
		MessageCount: len(msgs),
		Messages:     msgs,
	}
}

func TestTrimCodexAndAgySessions(t *testing.T) {
	t.Run("codex", func(t *testing.T) {
		home := t.TempDir()
		cwd := t.TempDir()
		codexHome := filepath.Join(home, ".codex")
		t.Setenv("HOME", home)
		t.Setenv("SM_CONFIG_DIR", "")
		t.Setenv("SM_SESSION_DIR", "")
		t.Setenv("SM_AGENTS_DIR", "")
		t.Setenv("CODEX_HOME", codexHome)
		_ = nativedirs.ApplyToProcess(nativedirs.Dirs{})

		noUnified := false
		p := presets.Preset{
			Name:          "codex-worker",
			Description:   "Codex trim test",
			Agent:         "codex",
			Model:         "gpt-5.6-luna",
			UnifiedConfig: &noUnified,
		}
		if err := presets.Create(home, p); err != nil {
			t.Fatal(err)
		}
		oldID, err := sessions.WriteCodexSessionFile(makeSixTurnSubagentSession("codex", cwd), codexHome, "openai")
		if err != nil {
			t.Fatalf("WriteCodexSessionFile: %v", err)
		}

		agentDir := AgentDir(home, "ax-codex-1")
		meta := AgentMeta{
			ID:                  "ax-codex-1",
			Name:                "cx",
			Preset:              p,
			Mode:                ModeYolo,
			Cwd:                 cwd,
			Session:             oldID,
			NativeID:            oldID,
			ContextTokens:       32000,
			ContextNotifiedStep: 2,
		}
		if err := WriteMeta(agentDir, meta); err != nil {
			t.Fatal(err)
		}
		d := &Daemon{
			Home:                home,
			Dir:                 agentDir,
			Runner:              &fakeStreamRunner{},
			Linger:              time.Minute,
			meta:                meta,
			agent:               &ExternalSubagentState{ID: meta.ID, Name: meta.Name, Option: p, Mode: meta.Mode, Cwd: cwd, Session: oldID, NativeID: oldID},
			contextTokens:       meta.ContextTokens,
			contextNotifiedStep: meta.ContextNotifiedStep,
		}

		resp := d.trim()
		if resp.Error != "" || !resp.Trimmed {
			t.Fatalf("codex trim failed: %+v", resp)
		}
		if resp.TurnsBefore != 6 || resp.OffloadedTurns != 1 || resp.SessionID == "" || resp.SessionID == oldID {
			t.Fatalf("unexpected codex trim response: %+v", resp)
		}
		if _, err := os.Stat(resp.OffloadPath); err != nil {
			t.Fatalf("offload file missing: %v", err)
		}
		newPath, err := sessions.FindCodexRollout(codexHome, resp.SessionID)
		if err != nil {
			t.Fatalf("FindCodexRollout(new): %v", err)
		}
		parsed, err := sessions.ParseNativeSessionFile("codex", newPath)
		if err != nil {
			t.Fatalf("ParseNativeSessionFile(codex): %v", err)
		}
		if !parsed.IsSubagent {
			t.Fatalf("trimmed codex session lost [sm:subagent] marker")
		}
		updated, err := ReadMeta(agentDir)
		if err != nil {
			t.Fatal(err)
		}
		if updated.Session != resp.SessionID || updated.ContextTokens != 0 || updated.ContextNotifiedStep != 0 {
			t.Fatalf("unexpected updated codex meta: %+v", updated)
		}
	})

	t.Run("agy", func(t *testing.T) {
		home := t.TempDir()
		cwd := t.TempDir()
		agyAppData := filepath.Join(home, ".gemini", "antigravity-cli")
		t.Setenv("HOME", home)
		t.Setenv("SM_CONFIG_DIR", "")
		t.Setenv("SM_SESSION_DIR", "")
		t.Setenv("SM_AGENTS_DIR", "")
		_ = nativedirs.ApplyToProcess(nativedirs.Dirs{})

		noUnified := false
		p := presets.Preset{
			Name:          "agy-worker",
			Description:   "AGY trim test",
			Agent:         "agy",
			Model:         "gemini-3-pro",
			UnifiedConfig: &noUnified,
		}
		if err := presets.Create(home, p); err != nil {
			t.Fatal(err)
		}
		oldID, err := sessions.WriteAgySessionFile(makeSixTurnSubagentSession("agy", cwd), agyAppData)
		if err != nil {
			t.Fatalf("WriteAgySessionFile: %v", err)
		}

		agentDir := AgentDir(home, "ax-agy-1")
		meta := AgentMeta{
			ID:                  "ax-agy-1",
			Name:                "ag",
			Preset:              p,
			Mode:                ModeYolo,
			Cwd:                 cwd,
			Session:             oldID,
			NativeID:            oldID,
			ContextTokens:       41000,
			ContextNotifiedStep: 4,
		}
		if err := WriteMeta(agentDir, meta); err != nil {
			t.Fatal(err)
		}
		d := &Daemon{
			Home:                home,
			Dir:                 agentDir,
			Runner:              &fakeStreamRunner{},
			Linger:              time.Minute,
			meta:                meta,
			agent:               &ExternalSubagentState{ID: meta.ID, Name: meta.Name, Option: p, Mode: meta.Mode, Cwd: cwd, Session: oldID, NativeID: oldID},
			contextTokens:       meta.ContextTokens,
			contextNotifiedStep: meta.ContextNotifiedStep,
		}

		resp := d.trim()
		if resp.Error != "" || !resp.Trimmed {
			t.Fatalf("agy trim failed: %+v", resp)
		}
		if resp.TurnsBefore != 6 || resp.OffloadedTurns != 1 || resp.SessionID == "" || resp.SessionID == oldID {
			t.Fatalf("unexpected agy trim response: %+v", resp)
		}
		if _, err := os.Stat(resp.OffloadPath); err != nil {
			t.Fatalf("offload file missing: %v", err)
		}
		newDB := filepath.Join(agyAppData, "conversations", resp.SessionID+".db")
		parsed, err := sessions.ParseNativeSessionFile("agy", newDB)
		if err != nil {
			t.Fatalf("ParseNativeSessionFile(agy): %v", err)
		}
		if !parsed.IsSubagent {
			t.Fatalf("trimmed agy session lost [sm:subagent] marker")
		}
		updated, err := ReadMeta(agentDir)
		if err != nil {
			t.Fatal(err)
		}
		if updated.Session != resp.SessionID || updated.ContextTokens != 0 || updated.ContextNotifiedStep != 0 {
			t.Fatalf("unexpected updated agy meta: %+v", updated)
		}
	})

	t.Run("claude preserves encoded project directory", func(t *testing.T) {
		home := t.TempDir()
		cwd := filepath.Join(t.TempDir(), "my_repo.v2")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		t.Setenv("SM_CONFIG_DIR", "")
		t.Setenv("SM_SESSION_DIR", "")
		t.Setenv("SM_AGENTS_DIR", "")
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		_ = nativedirs.ApplyToProcess(nativedirs.Dirs{})

		noUnified := false
		p := presets.Preset{
			Name:          "claude-encoded",
			Description:   "Claude encoded dir test",
			Agent:         "claude",
			Model:         "sonnet",
			UnifiedConfig: &noUnified,
		}
		if err := presets.Create(home, p); err != nil {
			t.Fatal(err)
		}
		// Simulate Claude CLI replacing '/', '_' and '.' with '-'.
		encodedDirName := strings.NewReplacer("/", "-", "_", "-", ".", "-").Replace(cwd)
		encodedProjectDir := filepath.Join(home, ".claude", "projects", encodedDirName)
		oldID, err := sessions.WriteClaudeSessionFileInDir(makeSixTurnSubagentSession("claude", cwd), encodedProjectDir)
		if err != nil {
			t.Fatalf("WriteClaudeSessionFileInDir: %v", err)
		}

		agentDir := AgentDir(home, "ax-claude-enc")
		meta := AgentMeta{
			ID:                  "ax-claude-enc",
			Name:                "ce",
			Preset:              p,
			Mode:                ModeYolo,
			Cwd:                 cwd,
			Session:             oldID,
			NativeID:            oldID,
			ContextTokens:       31000,
			ContextNotifiedStep: 2,
		}
		if err := WriteMeta(agentDir, meta); err != nil {
			t.Fatal(err)
		}
		d := &Daemon{
			Home:                home,
			Dir:                 agentDir,
			Runner:              &fakeStreamRunner{},
			Linger:              time.Minute,
			meta:                meta,
			agent:               &ExternalSubagentState{ID: meta.ID, Name: meta.Name, Option: p, Mode: meta.Mode, Cwd: cwd, Session: oldID, NativeID: oldID},
			contextTokens:       meta.ContextTokens,
			contextNotifiedStep: meta.ContextNotifiedStep,
		}

		resp := d.trim()
		if resp.Error != "" || !resp.Trimmed {
			t.Fatalf("claude encoded-dir trim failed: %+v", resp)
		}
		wantNewPath := filepath.Join(encodedProjectDir, resp.SessionID+".jsonl")
		if _, err := os.Stat(wantNewPath); err != nil {
			t.Fatalf("expected trimmed Claude session in encoded project dir %s: %v", wantNewPath, err)
		}
	})
}

func TestSteerDoesNotDeadlockWithConcurrentOnUsage(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "pi"), []byte("#!/bin/sh\necho 1.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SM_SUBAGENT_HOME", home)
	t.Setenv("SM_CONFIG_DIR", "")
	t.Setenv("SM_SESSION_DIR", "")
	t.Setenv("SM_AGENTS_DIR", "")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SM_CLI_INSTALL_ROOT", "")
	_ = nativedirs.ApplyToProcess(nativedirs.Dirs{})

	noUnified := false
	p := presets.Preset{
		Name:          "pi-steer",
		Description:   "Pi steer deadlock regression test",
		Agent:         "pi",
		Model:         "openai-codex/gpt-5.6-luna",
		UnifiedConfig: &noUnified,
	}
	if err := presets.Create(home, p); err != nil {
		t.Fatal(err)
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan struct{})
	promptStarted := make(chan struct{})
	writeJSON := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = outW.Write(append(b, '\n'))
	}
	go func() {
		defer close(done)
		defer outW.Close()
		scanner := bufio.NewScanner(inR)
		for scanner.Scan() {
			var req struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(scanner.Bytes(), &req) != nil {
				continue
			}
			switch req.Type {
			case "prompt":
				writeJSON(map[string]any{
					"type":    "response",
					"command": "prompt",
					"success": true,
					"data":    map[string]any{"disposition": "started"},
				})
				close(promptStarted)
			case "steer":
				// Emit a live usage event BEFORE the steer response on the same
				// stream: readLoop must invoke OnUsage -> d.handleUsage (which locks
				// d.mu) before it can read and deliver the steer response!
				writeJSON(map[string]any{
					"type": "message_end",
					"message": map[string]any{
						"role":       "assistant",
						"provider":   "openai-codex",
						"model":      "gpt-5.6-luna",
						"stopReason": "stop",
						"content":    []map[string]any{{"type": "text", "text": "mid-turn"}},
						"usage":      map[string]any{"input": 25000, "output": 100, "totalTokens": 25100},
					},
				})
				writeJSON(map[string]any{
					"type":    "response",
					"command": "steer",
					"success": true,
					"data":    map[string]any{"disposition": "queued"},
				})
				writeJSON(map[string]any{"type": "agent_end"})
				writeJSON(map[string]any{"type": "agent_settled"})
			}
		}
	}()

	runner := &customStreamRunner{
		start: func(runtime.CommandPlan) (*runtime.Stream, error) {
			return runtime.NewPipeStream(
				inW,
				outR,
				func() string { return "" },
				func() { _ = inW.Close(); _ = inR.Close() },
				func() error { <-done; return nil },
			), nil
		},
	}

	agentDir := AgentDir(home, "ax-steer-lock")
	meta := AgentMeta{
		ID:       "ax-steer-lock",
		Name:     "sl",
		Preset:   p,
		Mode:     ModeNormal,
		Cwd:      cwd,
		OwnerID:  "owner-test",
		OwnerPID: os.Getpid(),
		Socket:   socketPath(agentDir, "ax-steer-lock"),
	}
	if err := WriteMeta(agentDir, meta); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{
		Home:   home,
		Dir:    agentDir,
		Runner: runner,
		Linger: 5 * time.Second,
	}
	go func() { _ = RunDaemon(d) }()
	t.Cleanup(func() { d.shutdown() })

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := controlCall(meta.Socket, controlRequest{Op: "status"}); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not come up")
		}
		time.Sleep(20 * time.Millisecond)
	}

	if resp, err := controlCall(meta.Socket, controlRequest{Op: "send", Message: "start", Delivery: "steer"}); err != nil || resp.Disposition != "started" {
		t.Fatalf("initial send failed: resp=%+v err=%v", resp, err)
	}
	<-promptStarted

	steerDone := make(chan error, 1)
	go func() {
		resp, err := controlCall(meta.Socket, controlRequest{Op: "send", Message: "steer while usage arrives", Delivery: "steer"})
		if err != nil {
			steerDone <- err
			return
		}
		if resp.Disposition != "steered" {
			steerDone <- fmt.Errorf("disposition = %q, want steered", resp.Disposition)
			return
		}
		steerDone <- nil
	}()

	select {
	case err := <-steerDone:
		if err != nil {
			t.Fatalf("steer failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("steer deadlocked when OnUsage fired concurrently on readLoop")
	}

	waitForReports(t, agentDir, 1)
}

type customStreamRunner struct {
	start func(runtime.CommandPlan) (*runtime.Stream, error)
}

func (r *customStreamRunner) Execute(context.Context, runtime.CommandPlan, runtime.ExecuteOptions) (runtime.CommandResult, error) {
	return runtime.CommandResult{}, nil
}

func (r *customStreamRunner) StartStream(plan runtime.CommandPlan) (*runtime.Stream, error) {
	return r.start(plan)
}
