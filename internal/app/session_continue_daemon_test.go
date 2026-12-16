package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	transcript "github.com/xhcz/sessionman/protocol/transcript"
	"github.com/xhcz/sessionman/internal/runtime"
	"github.com/xhcz/sessionman/internal/sessions"
)

func TestParseContinueKeepAliveDefaultOffAndOverrides(t *testing.T) {
	t.Setenv(continueKeepAliveEnv, "")
	if d, err := parseContinueKeepAlive(false, ""); err != nil || d != 0 {
		t.Fatalf("default must be disabled (0), got (%v, %v)", d, err)
	}

	t.Setenv(continueKeepAliveEnv, "15m")
	if d, err := parseContinueKeepAlive(false, ""); err != nil || d != 15*time.Minute {
		t.Fatalf("env 15m expected, got (%v, %v)", d, err)
	}
	// Explicit --keep-alive 0 overrides env var.
	if d, err := parseContinueKeepAlive(true, "0"); err != nil || d != 0 {
		t.Fatalf("flag 0 must override env, got (%v, %v)", d, err)
	}

	t.Setenv(continueKeepAliveEnv, "true")
	if d, err := parseContinueKeepAlive(false, ""); err != nil || d != defaultContinueKeepAlive {
		t.Fatalf("env true expected %v, got (%v, %v)", defaultContinueKeepAlive, d, err)
	}

	if _, err := parseContinueKeepAlive(true, "-5s"); err == nil {
		t.Fatalf("expected error for negative duration")
	}
	if _, err := parseContinueKeepAlive(true, "bogus"); err == nil {
		t.Fatalf("expected error for invalid duration")
	}
}

func TestContinueDaemonScopeHashIsolation(t *testing.T) {
	ws := t.TempDir()
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("SM_NATIVE_CODEX_HOME", "set:"+codexHome)
	t.Setenv("CAVE_CURRENT_CHAT", "chats:1")
	t.Setenv("KERNEL_URL", "http://127.0.0.1:50001")
	t.Setenv(continueKeepAliveEnv, "15m")

	req := runtime.RunRequest{Mode: "yolo"}
	h1 := continueDaemonScopeHash("codex", ws, req, 1001)

	// Changing keep-alive TTL env does NOT split scope.
	t.Setenv(continueKeepAliveEnv, "30m")
	if h2 := continueDaemonScopeHash("codex", ws, req, 1001); h2 != h1 {
		t.Fatalf("changing %s should not alter scope hash", continueKeepAliveEnv)
	}

	// Changing chat env MUST isolate scope.
	t.Setenv("CAVE_CURRENT_CHAT", "chats:2")
	if hChat := continueDaemonScopeHash("codex", ws, req, 1001); hChat == h1 {
		t.Fatalf("different CAVE_CURRENT_CHAT must produce different scope hash")
	}
	t.Setenv("CAVE_CURRENT_CHAT", "chats:1")

	// Changing owner PID MUST isolate scope.
	if hPID := continueDaemonScopeHash("codex", ws, req, 1002); hPID == h1 {
		t.Fatalf("different owner PID must produce different scope hash")
	}

	// Changing config.toml MUST isolate scope.
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("[features]\nrespect_system_proxy = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if hCfg := continueDaemonScopeHash("codex", ws, req, 1001); hCfg == h1 {
		t.Fatalf("changed config.toml must produce different scope hash")
	}
}

// writeRolloutFakeCodex creates a fake `codex` binary that speaks app-server
// JSON-RPC AND writes real Codex rollout JSONL files so ParseNativeProtocolFile
// and continueTranscriptStream execute end-to-end.
func writeRolloutFakeCodex(t *testing.T) string {
	t.Helper()
	binDir := t.TempDir()
	script := `#!/usr/bin/env python3
import datetime, glob, json, os, sys, time, uuid

args = sys.argv[1:]
if "app-server" not in args:
    # Support drivers.CodexProvider config probe if invoked.
    print(json.dumps({"model_provider": "openai"}))
    sys.exit(0)

codex_home = os.environ["CODEX_HOME"]
rollout_by_tid = {}
steered_by_tid = {}

def now_iso():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")

def find_or_create_rollout(tid, cwd):
    if tid in rollout_by_tid and os.path.exists(rollout_by_tid[tid]):
        return rollout_by_tid[tid]
    matches = glob.glob(os.path.join(codex_home, "sessions", "*", "*", "*", f"*{tid}*.jsonl"))
    if matches:
        rollout_by_tid[tid] = matches[0]
        return matches[0]
    day_dir = os.path.join(codex_home, "sessions", "2026", "12", "05")
    os.makedirs(day_dir, exist_ok=True)
    path = os.path.join(day_dir, f"rollout-2026-12-05T12-00-00-{tid}.jsonl")
    meta = {
        "type": "session_meta",
        "timestamp": now_iso(),
        "payload": {
            "id": tid,
            "session_id": tid,
            "cwd": cwd,
            "timestamp": now_iso(),
            "originator": "codex",
            "cli_version": "0.173.0",
            "source": "cli",
            "model_provider": "openai",
        },
    }
    with open(path, "w") as f:
        f.write(json.dumps(meta) + "\n")
    rollout_by_tid[tid] = path
    return path

def append_records(path, recs):
    with open(path, "a") as f:
        for r in recs:
            f.write(json.dumps(r) + "\n")
        f.flush()

active_hang_turn = None

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    req = json.loads(line)
    rid = req.get("id")
    m = req.get("method")
    p = req.get("params") or {}
    if m == "initialize":
        print(json.dumps({"id": rid, "result": {"ok": True}}), flush=True)
    elif m == "config/read":
        print(json.dumps({"id": rid, "result": {"config": {"model_provider": "openai"}}}), flush=True)
    elif m == "hooks/list":
        print(json.dumps({"id": rid, "result": {"data": []}}), flush=True)
    elif m == "thread/start":
        tid = str(uuid.uuid4())
        find_or_create_rollout(tid, p.get("cwd", "/tmp"))
        print(json.dumps({"id": rid, "result": {"thread": {"id": tid}}}), flush=True)
    elif m == "thread/resume":
        tid = p["threadId"]
        find_or_create_rollout(tid, p.get("cwd", "/tmp"))
        print(json.dumps({"id": rid, "result": {"thread": {"id": tid}}}), flush=True)
    elif m == "thread/inject_items":
        tid = p["threadId"]
        path = find_or_create_rollout(tid, "/tmp")
        ts = now_iso()
        recs = [{"type": "response_item", "timestamp": ts, "payload": item} for item in (p.get("items") or [])]
        append_records(path, recs)
        print(json.dumps({"id": rid, "result": {}}), flush=True)
    elif m == "turn/start":
        tid = p["threadId"]
        txt = (p.get("input") or [{}])[0].get("text", "")
        turn_id = f"turn-{rid}"
        path = find_or_create_rollout(tid, "/tmp")
        print(json.dumps({"id": rid, "result": {"turn": {"id": turn_id}}}), flush=True)
        print(json.dumps({"method": "turn/started", "params": {"threadId": tid, "turn": {"id": turn_id}}}), flush=True)
        if txt in ("wait-steer", "wait-cancel"):
            active_hang_turn = (tid, turn_id, txt, path)
            continue
        # Count total response_item messages in rollout to prove context visibility!
        with open(path) as f:
            existing_items = sum(1 for l in f if json.loads(l).get("type") == "response_item")
        ts = now_iso()
        reply_text = f"reply:{txt}:ctx_items={existing_items}"
        msg_id = f"msg_{uuid.uuid4().hex[:12]}"
        append_records(path, [
            {"type": "response_item", "timestamp": ts, "payload": {"type": "message", "role": "user", "content": [{"type": "input_text", "text": txt}]}},
            {"type": "response_item", "timestamp": ts, "payload": {"type": "message", "role": "assistant", "id": msg_id, "content": [{"type": "output_text", "text": reply_text}]}},
        ])
        print(json.dumps({"method": "item/completed", "params": {"threadId": tid, "item": {"type": "agentMessage", "text": reply_text}}}), flush=True)
        print(json.dumps({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "completed"}}}), flush=True)
    elif m == "turn/steer":
        tid = p["threadId"]
        steer_txt = (p.get("input") or [{}])[0].get("text", "")
        print(json.dumps({"id": rid, "result": {}}), flush=True)
        if active_hang_turn and active_hang_turn[0] == tid:
            _, turn_id, orig_txt, path = active_hang_turn
            active_hang_turn = None
            ts = now_iso()
            reply_text = f"steered:{orig_txt}+{steer_txt}"
            msg_id = f"msg_{uuid.uuid4().hex[:12]}"
            append_records(path, [
                {"type": "response_item", "timestamp": ts, "payload": {"type": "message", "role": "user", "content": [{"type": "input_text", "text": orig_txt}]}},
                {"type": "response_item", "timestamp": ts, "payload": {"type": "message", "role": "assistant", "id": msg_id, "content": [{"type": "output_text", "text": reply_text}]}},
            ])
            print(json.dumps({"method": "item/completed", "params": {"threadId": tid, "item": {"type": "agentMessage", "text": reply_text}}}), flush=True)
            print(json.dumps({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "completed"}}}), flush=True)
    elif m == "turn/interrupt":
        tid = p["threadId"]
        turn_id = p["turnId"]
        print(json.dumps({"id": rid, "result": {}}), flush=True)
        active_hang_turn = None
        print(json.dumps({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "interrupted"}}}), flush=True)
`
	codexPath := filepath.Join(binDir, "codex")
	if err := os.WriteFile(codexPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return binDir
}

func sendDaemonTurn(t *testing.T, sockPath string, req continueDaemonRequest, duplexFrames []string) ([]string, sessions.ProtocolSession, string) {
	t.Helper()
	conn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		t.Fatalf("dial daemon: %v", err)
	}
	defer conn.Close()
	raw, _ := json.Marshal(req)
	if _, err := conn.Write(append(raw, '\n')); err != nil {
		t.Fatalf("write req: %v", err)
	}
	if len(duplexFrames) > 0 {
		go func() {
			time.Sleep(120 * time.Millisecond)
			for _, f := range duplexFrames {
				_, _ = conn.Write([]byte(f + "\n"))
				time.Sleep(50 * time.Millisecond)
			}
		}()
	}
	r := bufio.NewReader(conn)
	var events []string
	var finalSession sessions.ProtocolSession
	var errMsg string
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			break
		}
		var frame continueDaemonFrame
		if json.Unmarshal(bytes.TrimSpace(line), &frame) != nil {
			continue
		}
		switch frame.Kind {
		case "event":
			events = append(events, string(frame.Data))
			var ev struct {
				Type    string                   `json:"type"`
				Session sessions.ProtocolSession `json:"session"`
			}
			if json.Unmarshal(frame.Data, &ev) == nil && ev.Type == "result" {
				finalSession = ev.Session
			}
		case "output":
			var s string
			_ = json.Unmarshal(frame.Data, &s)
			_ = json.Unmarshal([]byte(s), &finalSession)
		case "error":
			errMsg = frame.Error
		case "done":
			return events, finalSession, errMsg
		case "busy":
			return events, finalSession, "busy"
		}
	}
	return events, finalSession, errMsg
}

func userMsg(id, text string) sessions.ProtocolMessage {
	return sessions.ProtocolMessage{
		ID:         id,
		Source:     transcript.SourceUser,
		Mutability: transcript.MutabilityDelta,
		Content:    []transcript.ContentBlock{{Type: transcript.BlockText, Text: text}},
	}
}

func s1Msg(id, text string) sessions.ProtocolMessage {
	return sessions.ProtocolMessage{
		ID:         id,
		Source:     transcript.SourceS1,
		Mutability: transcript.MutabilityCurrent,
		Slot:       "board-overview",
		Content:    []transcript.ContentBlock{{Type: transcript.BlockText, Text: text}},
	}
}

func TestContinueDaemonEndToEndWarmReuseInjectStandbySteerCancelAndIdleTTL(t *testing.T) {
	codexHome := t.TempDir()
	ws := t.TempDir()
	fakeBinDir := writeRolloutFakeCodex(t)
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("SM_NATIVE_CODEX_HOME", "set:"+codexHome)
	t.Setenv("PATH", fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	sockDir, err := os.MkdirTemp("", "smcd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "t.sock")

	application := New(false, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	d := newContinueDaemon(application, sockPath, 10*time.Second, os.Getpid())

	runCtx, stopDaemon := context.WithCancel(context.Background())
	defer stopDaemon()
	daemonDone := make(chan error, 1)
	go func() { daemonDone <- d.Run(runCtx) }()

	// Wait for socket ready.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := net.DialTimeout("unix", sockPath, 100*time.Millisecond); err == nil {
			c.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	baseReq := runtime.RunRequest{Model: "gpt-6.2-sol", Effort: "medium", Mode: "yolo", SystemPrompt: "sys prompt"}

	// Turn 1: Cold resume with 1 history item + 1 prompt.
	h1 := []sessions.ProtocolMessage{s1Msg("b1", "board-v1")}
	p1 := userMsg("u1", "first")
	_, out1, err1 := sendDaemonTurn(t, sockPath, continueDaemonRequest{
		Op:        "turn",
		Agent:     "codex",
		Request:   baseReq,
		Workspace: ws,
		Session:   sessions.ProtocolSession{ProtocolVersion: transcript.ProtocolVersion, Workspace: ws, Messages: append(append([]sessions.ProtocolMessage{}, h1...), p1)},
		Stream:    true,
	}, nil)
	if err1 != "" {
		t.Fatalf("Turn 1 error: %s", err1)
	}
	if len(out1.Messages) != 1 || !strings.Contains(transcript.TextContent(out1.Messages[0]), "reply:first:ctx_items=1") {
		t.Fatalf("Turn 1 unexpected delta: %+v", out1.Messages)
	}

	// Wait briefly for async standby thread to register.
	time.Sleep(150 * time.Millisecond)

	// Turn 2: Exact warm continuation (history = h1 + p1 + out1.Messages).
	h2 := append(append(append([]sessions.ProtocolMessage{}, h1...), p1), out1.Messages...)
	p2 := userMsg("u2", "second")
	_, out2, err2 := sendDaemonTurn(t, sockPath, continueDaemonRequest{
		Op:        "turn",
		Agent:     "codex",
		Request:   baseReq,
		Workspace: ws,
		Session:   sessions.ProtocolSession{ProtocolVersion: transcript.ProtocolVersion, Workspace: ws, Messages: append(append([]sessions.ProtocolMessage{}, h2...), p2)},
		Stream:    true,
	}, nil)
	if err2 != "" {
		t.Fatalf("Turn 2 error: %s", err2)
	}
	if len(out2.Messages) != 1 || !strings.Contains(transcript.TextContent(out2.Messages[0]), "reply:second:ctx_items=3") {
		t.Fatalf("Turn 2 unexpected delta: %+v", out2.Messages)
	}
	if out2.ID != out1.ID {
		t.Fatalf("Turn 2 should reuse same warm thread %s, got %s", out1.ID, out2.ID)
	}
	if !strings.Contains(out2.Messages[0].ID, "-t2:") {
		t.Fatalf("Turn 2 delta ID should have unique turn suffix (-t2:), got %q", out2.Messages[0].ID)
	}

	// Turn 3: Prefix-append continuation (Engram reuse appending an updated board-overview s1 node).
	h3 := append(append(append([]sessions.ProtocolMessage{}, h2...), p2), out2.Messages...)
	h3 = append(h3, s1Msg("b2", "board-v2"))
	p3 := userMsg("u3", "third")
	_, out3, err3 := sendDaemonTurn(t, sockPath, continueDaemonRequest{
		Op:        "turn",
		Agent:     "codex",
		Request:   baseReq,
		Workspace: ws,
		Session:   sessions.ProtocolSession{ProtocolVersion: transcript.ProtocolVersion, Workspace: ws, Messages: append(append([]sessions.ProtocolMessage{}, h3...), p3)},
		Stream:    true,
	}, nil)
	if err3 != "" {
		t.Fatalf("Turn 3 error: %s", err3)
	}
	// Rollout had 5 items after Turn 2 + 1 injected board-v2 = 6 items before Turn 3!
	if len(out3.Messages) != 1 || !strings.Contains(transcript.TextContent(out3.Messages[0]), "reply:third:ctx_items=6") {
		t.Fatalf("Turn 3 unexpected delta: %+v", out3.Messages)
	}
	if out3.ID != out1.ID {
		t.Fatalf("Turn 3 should keep warm thread %s via inject_items, got %s", out1.ID, out3.ID)
	}

	// Turn 4: Prefix MISS (brand new history) -> hits pre-warmed standby thread!
	hFresh := []sessions.ProtocolMessage{s1Msg("b-fresh", "fresh-board"), userMsg("uf0", "old")}
	p4 := userMsg("u4", "fourth-fresh")
	_, out4, err4 := sendDaemonTurn(t, sockPath, continueDaemonRequest{
		Op:        "turn",
		Agent:     "codex",
		Request:   baseReq,
		Workspace: ws,
		Session:   sessions.ProtocolSession{ProtocolVersion: transcript.ProtocolVersion, Workspace: ws, Messages: append(append([]sessions.ProtocolMessage{}, hFresh...), p4)},
		Stream:    false,
		Output:    OutputJSON,
	}, nil)
	if err4 != "" {
		t.Fatalf("Turn 4 error: %s", err4)
	}
	if out4.ID == out1.ID {
		t.Fatalf("Turn 4 prefix miss must NOT reuse old thread %s", out1.ID)
	}
	if len(out4.Messages) != 1 || !strings.Contains(transcript.TextContent(out4.Messages[0]), "reply:fourth-fresh:ctx_items=2") {
		t.Fatalf("Turn 4 unexpected delta: %+v", out4.Messages)
	}

	// Wait for new standby thread before duplex steer/cancel checks.
	time.Sleep(150 * time.Millisecond)

	// Turn 5: Duplex steer succeeds AND concurrent busy probe returns "busy".
	h5 := append(append(append([]sessions.ProtocolMessage{}, hFresh...), p4), out4.Messages...)
	p5 := userMsg("u5", "wait-steer")
	busyCh := make(chan string, 1)
	go func() {
		time.Sleep(60 * time.Millisecond)
		_, _, busyErr := sendDaemonTurn(t, sockPath, continueDaemonRequest{
			Op: "turn", Agent: "codex", Request: baseReq, Workspace: ws,
			Session: sessions.ProtocolSession{ProtocolVersion: transcript.ProtocolVersion, Workspace: ws, Messages: []sessions.ProtocolMessage{userMsg("ub", "concurrent")}},
		}, nil)
		busyCh <- busyErr
	}()
	events5, out5, err5 := sendDaemonTurn(t, sockPath, continueDaemonRequest{
		Op:        "turn",
		Agent:     "codex",
		Request:   baseReq,
		Workspace: ws,
		Session:   sessions.ProtocolSession{ProtocolVersion: transcript.ProtocolVersion, Workspace: ws, Messages: append(append([]sessions.ProtocolMessage{}, h5...), p5)},
		Stream:    true,
		Duplex:    true,
	}, []string{`{"type":"steer","id":"s1","message":"nudge"}`})
	if err5 != "" {
		t.Fatalf("Turn 5 steer error: %s", err5)
	}
	if gotBusy := <-busyCh; gotBusy != "busy" {
		t.Fatalf("expected concurrent call to get busy, got %q", gotBusy)
	}
	sawAck := false
	for _, ev := range events5 {
		if strings.Contains(ev, `"type":"steer_ack"`) && strings.Contains(ev, `"disposition":"steered"`) {
			sawAck = true
		}
	}
	if !sawAck {
		t.Fatalf("expected steer_ack event, got %v", events5)
	}
	if len(out5.Messages) != 1 || !strings.Contains(transcript.TextContent(out5.Messages[0]), "steered:wait-steer+nudge") {
		t.Fatalf("Turn 5 unexpected steered delta: %+v", out5.Messages)
	}

	// Turn 6: Duplex cancel interrupts cleanly and invalidates active thread.
	h6 := append(append(append([]sessions.ProtocolMessage{}, h5...), p5), out5.Messages...)
	p6 := userMsg("u6", "wait-cancel")
	_, _, err6 := sendDaemonTurn(t, sockPath, continueDaemonRequest{
		Op:        "turn",
		Agent:     "codex",
		Request:   baseReq,
		Workspace: ws,
		Session:   sessions.ProtocolSession{ProtocolVersion: transcript.ProtocolVersion, Workspace: ws, Messages: append(append([]sessions.ProtocolMessage{}, h6...), p6)},
		Stream:    true,
		Duplex:    true,
	}, []string{`{"type":"cancel"}`})
	if !strings.Contains(err6, "cancel") {
		t.Fatalf("Turn 6 expected cancel error, got %q", err6)
	}
	if d.activeThreadID != "" {
		t.Fatalf("cancelled turn must invalidate activeThreadID, still %q", d.activeThreadID)
	}

	d.statsMu.Lock()
	st := d.stats
	d.statsMu.Unlock()
	if st.Spawns != 1 || st.ColdResumes != 1 || st.WarmHits < 3 || st.InjectAppends != 1 || st.StandbyHits != 1 {
		t.Fatalf("unexpected daemon stats: %+v (want Spawns=1 ColdResumes=1 WarmHits>=3 InjectAppends=1 StandbyHits=1)", st)
	}

	// Graceful stop shuts down daemon and removes socket.
	sendContinueDaemonStop(sockPath)
	select {
	case err := <-daemonDone:
		if err != nil {
			t.Fatalf("daemon exited with error: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for daemon stop")
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected socket %s removed on stop", sockPath)
	}
}

func TestContinueDaemonIdleTTLReapsCleanly(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "smcd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "i.sock")
	application := New(false, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	d := newContinueDaemon(application, sockPath, 120*time.Millisecond, os.Getpid())

	done := make(chan error, 1)
	go func() { done <- d.Run(context.Background()) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("idle daemon exited with error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("expected daemon to exit after idle TTL")
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected socket cleaned up after idle TTL")
	}
}

func TestContinueCLIDefaultOffAndOptInDaemonRoundTrip(t *testing.T) {
	smBin := filepath.Join(t.TempDir(), "sm")
	build := exec.Command("go", "build", "-o", smBin, "../../cmd/sm")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build sm: %v\n%s", err, out)
	}

	codexHome := t.TempDir()
	ws := t.TempDir()
	fakeBinDir := writeRolloutFakeCodex(t)
	daemonDir, err := os.MkdirTemp("", "smcd-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Stop any test daemons before removing temp dir.
		if entries, err := os.ReadDir(daemonDir); err == nil {
			for _, e := range entries {
				if strings.HasSuffix(e.Name(), ".sock") {
					sendContinueDaemonStop(filepath.Join(daemonDir, e.Name()))
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
		_ = os.RemoveAll(daemonDir)
	})

	runSM := func(extraArgs []string, sess sessions.ProtocolSession) sessions.ProtocolSession {
		t.Helper()
		args := append([]string{"session", "continue", "codex", "--stream", "--duplex", "--mode", "yolo", "--workspace", ws}, extraArgs...)
		cmd := exec.Command(smBin, args...)
		cmd.Env = append(os.Environ(),
			"CODEX_HOME="+codexHome,
			"SM_CONTINUE_DAEMON_DIR="+daemonDir,
			"SM_CONTINUE_KEEP_ALIVE=",
			"PATH="+fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		)
		raw, _ := json.Marshal(sess)
		cmd.Stdin = bytes.NewReader(append(raw, '\n'))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("sm %v failed: %v\n%s", args, err, out)
		}
		var result sessions.ProtocolSession
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			var ev struct {
				Type    string                   `json:"type"`
				Session sessions.ProtocolSession `json:"session"`
			}
			if json.Unmarshal([]byte(line), &ev) == nil && ev.Type == "result" {
				result = ev.Session
			}
		}
		if len(result.Messages) == 0 {
			t.Fatalf("sm %v returned no result messages:\n%s", args, out)
		}
		return result
	}

	// 1. Default OFF: no --keep-alive and empty env must spawn ZERO daemons.
	h0 := []sessions.ProtocolMessage{s1Msg("b0", "board")}
	p0 := userMsg("u0", "default-off")
	res0 := runSM(nil, sessions.ProtocolSession{
		ProtocolVersion: transcript.ProtocolVersion,
		ID:              "wake-0",
		Provider:        "codex",
		Workspace:       ws,
		Messages:        append(append([]sessions.ProtocolMessage{}, h0...), p0),
	})
	if !strings.Contains(transcript.TextContent(res0.Messages[0]), "reply:default-off:ctx_items=1") {
		t.Fatalf("default-off unexpected reply: %+v", res0.Messages)
	}
	if entries, err := os.ReadDir(daemonDir); err == nil && len(entries) != 0 {
		t.Fatalf("default-off mode must not create daemon files, found %d", len(entries))
	}

	// 2. Opt-in --keep-alive 15s: Turn 1 spawns daemon, Turn 2 reuses warm thread.
	p1 := userMsg("u1", "optin-turn1")
	res1 := runSM([]string{"--keep-alive", "15s"}, sessions.ProtocolSession{
		ProtocolVersion: transcript.ProtocolVersion,
		ID:              "wake-1",
		Provider:        "codex",
		Workspace:       ws,
		Messages:        append(append([]sessions.ProtocolMessage{}, h0...), p1),
	})
	if !strings.Contains(transcript.TextContent(res1.Messages[0]), "reply:optin-turn1:ctx_items=1") {
		t.Fatalf("opt-in turn 1 unexpected reply: %+v", res1.Messages)
	}

	h2 := append(append(append([]sessions.ProtocolMessage{}, h0...), p1), res1.Messages...)
	p2 := userMsg("u2", "optin-turn2")
	res2 := runSM([]string{"--keep-alive", "15s"}, sessions.ProtocolSession{
		ProtocolVersion: transcript.ProtocolVersion,
		ID:              "wake-2",
		Provider:        "codex",
		Workspace:       ws,
		Messages:        append(append([]sessions.ProtocolMessage{}, h2...), p2),
	})
	if res2.ID != res1.ID {
		t.Fatalf("expected opt-in turn 2 to reuse warm thread %s, got %s", res1.ID, res2.ID)
	}
	if !strings.Contains(transcript.TextContent(res2.Messages[0]), "reply:optin-turn2:ctx_items=3") {
		t.Fatalf("opt-in turn 2 unexpected reply: %+v", res2.Messages)
	}
	if !strings.Contains(res2.Messages[0].ID, "-t2:") {
		t.Fatalf("expected turn 2 delta ID to carry -t2: suffix, got %q", res2.Messages[0].ID)
	}
}
