package codexrpc

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xhcz/sessionman/internal/headless"
	"github.com/xhcz/sessionman/internal/runtime"
)

func writeFakeCodexAppServer(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fake-codex")
	if err := os.WriteFile(p, []byte("#!/usr/bin/env python3\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestClientKeepAliveMultiTurnStandbyInjectAndGracefulCancel(t *testing.T) {
	fake := writeFakeCodexAppServer(t, `
import json, sys, time
init_count = 0
thread_seq = 0
injected = {}
for line in sys.stdin:
    req = json.loads(line)
    rid = req.get("id")
    m = req.get("method")
    p = req.get("params") or {}
    if m == "initialize":
        init_count += 1
        print(json.dumps({"id": rid, "result": {"initCount": init_count}}), flush=True)
    elif m == "thread/start":
        thread_seq += 1
        tid = f"00000000-0000-4000-8000-{thread_seq:012d}"
        print(json.dumps({"id": rid, "result": {"thread": {"id": tid}}}), flush=True)
    elif m == "thread/resume":
        tid = p["threadId"]
        print(json.dumps({"id": rid, "result": {"thread": {"id": tid}}}), flush=True)
    elif m == "thread/inject_items":
        tid = p["threadId"]
        injected.setdefault(tid, []).extend(p.get("items") or [])
        print(json.dumps({"id": rid, "result": {}}), flush=True)
    elif m == "turn/start":
        tid = p["threadId"]
        txt = (p.get("input") or [{}])[0].get("text", "")
        turn_id = f"turn-{rid}"
        print(json.dumps({"id": rid, "result": {"turn": {"id": turn_id}}}), flush=True)
        print(json.dumps({"method": "turn/started", "params": {"threadId": tid, "turn": {"id": turn_id}}}), flush=True)
        if txt == "hang":
            # Wait for turn/interrupt
            continue
        reply = f"echo:{txt}:injected={len(injected.get(tid, []))}"
        print(json.dumps({"method": "item/completed", "params": {"threadId": tid, "item": {"type": "agentMessage", "text": reply}}}), flush=True)
        print(json.dumps({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "completed"}}}), flush=True)
    elif m == "turn/interrupt":
        tid = p["threadId"]
        turn_id = p["turnId"]
        print(json.dumps({"id": rid, "result": {}}), flush=True)
        print(json.dumps({"method": "turn/completed", "params": {"threadId": tid, "turn": {"id": turn_id, "status": "interrupted"}}}), flush=True)
`)
	stream, err := (runtime.ExecRunner{}).StartStream(runtime.CommandPlan{Executable: fake})
	if err != nil {
		t.Fatalf("StartStream: %v", err)
	}
	defer func() {
		_ = stream.CloseStdin()
		_ = stream.Wait()
	}()

	client := New(stream, Options{KeepAlive: true}, headless.Handlers{})
	ctx := context.Background()

	// Initialize is idempotent.
	if err := client.Initialize(ctx); err != nil {
		t.Fatalf("Initialize 1: %v", err)
	}
	if err := client.Initialize(ctx); err != nil {
		t.Fatalf("Initialize 2: %v", err)
	}

	// Open active thread and run turn 1.
	t1, err := client.OpenThread(ctx, "", map[string]any{"cwd": t.TempDir()})
	if err != nil {
		t.Fatalf("OpenThread: %v", err)
	}

	var mu sync.Mutex
	var seenLines int
	client.SetHandlers(headless.Handlers{
		OnLine: func(string) {
			mu.Lock()
			seenLines++
			mu.Unlock()
		},
	})
	res1, err := client.Turn(ctx, "hello", nil)
	if err != nil || !res1.Completed || res1.Text != "echo:hello:injected=0" {
		t.Fatalf("Turn 1 unexpected: res=%+v err=%v", res1, err)
	}

	// Start standby thread must NOT clobber active thread t1.
	standby, err := client.StartStandbyThread(ctx, map[string]any{"cwd": t.TempDir()})
	if err != nil || standby == "" || standby == t1 {
		t.Fatalf("StartStandbyThread: standby=%q t1=%q err=%v", standby, t1, err)
	}

	// Inject 2 items into t1 and run turn 2 on the same active thread.
	if err := client.InjectItems(ctx, t1, []map[string]any{
		{"type": "message", "role": "developer", "content": []any{map[string]any{"type": "input_text", "text": "board"}}},
		{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "ctx"}}},
	}); err != nil {
		t.Fatalf("InjectItems: %v", err)
	}
	res2, err := client.Turn(ctx, "second", nil)
	if err != nil || !res2.Completed || res2.Text != "echo:second:injected=2" {
		t.Fatalf("Turn 2 unexpected: res=%+v err=%v", res2, err)
	}

	// Graceful cancel on ctx.Done() with KeepAlive: true keeps app-server alive.
	cancelCtx, cancel := context.WithCancel(ctx)
	ready := make(chan struct{})
	doneCh := make(chan error, 1)
	go func() {
		_, err := client.Turn(cancelCtx, "hang", func() { close(ready) })
		doneCh <- err
	}()
	<-ready
	cancel()
	select {
	case err := <-doneCh:
		if err == nil {
			t.Fatalf("expected context canceled error")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for graceful cancel")
	}
	if !client.Alive() {
		t.Fatalf("expected KeepAlive client to stay alive after graceful interrupt")
	}

	// Switch to standby thread and verify app-server still serves new turns.
	client.SetActiveThread(standby)
	res3, err := client.Turn(ctx, "after-cancel", nil)
	if err != nil || !res3.Completed || !strings.Contains(res3.Text, "echo:after-cancel:injected=0") {
		t.Fatalf("Turn 3 on standby unexpected: res=%+v err=%v", res3, err)
	}
	mu.Lock()
	if seenLines == 0 {
		t.Fatalf("expected OnLine handler to receive events")
	}
	mu.Unlock()
	_ = json.RawMessage(nil)
}

func TestCancelBeforeTurnIDInterruptsOnce(t *testing.T) {
	for _, source := range []string{"notification", "response"} {
		t.Run(source, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				requests, stdin := io.Pipe()
				stdout, responses := io.Pipe()
				defer requests.Close()
				defer stdin.Close()
				defer stdout.Close()
				defer responses.Close()
				client := New(runtime.NewPipeStream(stdin, stdout, nil, nil, nil), Options{}, headless.Handlers{})
				client.SetActiveThread("test-thread")
				decoder := json.NewDecoder(requests)
				encoder := json.NewEncoder(responses)
				read := func(method string) (int, map[string]string) {
					t.Helper()
					var req struct {
						ID     int
						Method string
						Params map[string]json.RawMessage
					}
					if err := decoder.Decode(&req); err != nil || req.Method != method {
						t.Fatalf("request = %+v, %v; want %s", req, err, method)
					}
					params := map[string]string{}
					for _, key := range []string{"threadId", "turnId"} {
						var value string
						_ = json.Unmarshal(req.Params[key], &value)
						params[key] = value
					}
					return req.ID, params
				}
				send := func(msg any) {
					t.Helper()
					if err := encoder.Encode(msg); err != nil {
						t.Fatal(err)
					}
				}
				respondStarted := func(id int, turnID string) {
					send(map[string]any{"id": id, "result": map[string]any{"turn": map[string]string{"id": turnID}}})
				}
				notify := func(method, turnID, status string) {
					send(map[string]any{"method": method, "params": map[string]any{
						"threadId": "test-thread", "turn": map[string]string{"id": turnID, "status": status},
					}})
				}
				type result struct {
					headless.TurnResult
					err error
				}
				run := func() <-chan result {
					done := make(chan result, 1)
					go func() {
						out, err := client.Turn(t.Context(), "test", nil)
						done <- result{out, err}
					}()
					return done
				}
				first := run()
				startID, _ := read("turn/start")
				if err := client.Cancel(); err != nil {
					t.Fatal(err)
				}
				if source == "notification" {
					notify("turn/started", "first", "inProgress")
				} else {
					respondStarted(startID, "first")
				}
				interruptID, params := read("turn/interrupt")
				if params["threadId"] != "test-thread" || params["turnId"] != "first" {
					t.Fatalf("interrupt params: %v", params)
				}
				if source == "notification" {
					respondStarted(startID, "first")
				} else {
					notify("turn/started", "first", "inProgress")
				}
				send(map[string]any{"id": interruptID, "result": map[string]any{}})
				notify("turn/completed", "first", "interrupted")
				if got := <-first; got.err != nil || !got.Cancelled {
					t.Fatalf("first turn = %+v", got)
				}

				second := run()
				secondID, _ := read("turn/start")
				respondStarted(secondID, "second")
				notify("turn/started", "second", "inProgress")
				notify("turn/completed", "second", "completed")
				if got := <-second; got.err != nil || !got.Completed {
					t.Fatalf("second turn = %+v", got)
				}
			})
		})
	}
}
