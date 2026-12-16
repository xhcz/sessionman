package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/xhcz/sessionman/internal/headless"
	"github.com/xhcz/sessionman/internal/runtime"
)

type fakeACPReq struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func startFakeACPStream(t *testing.T, onPrompt func(req fakeACPReq, send func(any))) (*runtime.Stream, func()) {
	t.Helper()
	clientToSrvR, clientToSrvW := io.Pipe()
	srvToClientR, srvToClientW := io.Pipe()

	var writeMu sync.Mutex
	send := func(msg any) {
		raw, err := json.Marshal(msg)
		if err != nil {
			return
		}
		writeMu.Lock()
		_, _ = srvToClientW.Write(append(raw, '\n'))
		writeMu.Unlock()
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer srvToClientW.Close()
		scanner := bufio.NewScanner(clientToSrvR)
		for scanner.Scan() {
			var req fakeACPReq
			if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
				continue
			}
			switch req.Method {
			case "initialize":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"protocolVersion": 1},
				})
			case "session/new":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"sessionId": "sess-1"},
				})
			case "session/prompt":
				onPrompt(req, send)
			}
		}
	}()

	stream := runtime.NewPipeStream(
		clientToSrvW,
		srvToClientR,
		func() string { return "" },
		func() { _ = clientToSrvW.Close() },
		func() error { <-done; return nil },
	)
	cleanup := func() {
		_ = stream.CloseStdin()
		_ = stream.Wait()
	}
	return stream, cleanup
}

func TestClientOnUsageLiveAndFallback(t *testing.T) {
	promptNum := 0
	stream, cleanup := startFakeACPStream(t, func(req fakeACPReq, send func(any)) {
		promptNum++
		if promptNum == 1 {
			// Prompt 1: sends two live usage_updates plus a different-session usage_update,
			// then returns a prompt response with its own usage (which must NOT re-fire OnUsage).
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "other-session",
					"update": map[string]any{
						"sessionUpdate": "usage_update",
						"used":          99999,
						"size":          200000,
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "sess-1",
					"update": map[string]any{
						"sessionUpdate": "usage_update",
						"used":          1200,
						"size":          200000,
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "sess-1",
					"update": map[string]any{
						"sessionUpdate": "usage_update",
						"used":          3400,
						"size":          200000,
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"stopReason": "end_turn",
					"usage": map[string]any{
						"inputTokens":  9999,
						"outputTokens": 500,
					},
				},
			})
			return
		}
		// Prompt 2: no usage_update notification; only session/prompt response usage.
		send(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"stopReason": "end_turn",
				"usage": map[string]any{
					"inputTokens":  500,
					"outputTokens": 100,
					"totalTokens":  600,
				},
			},
		})
	})
	defer cleanup()

	var events []string
	var usages []json.RawMessage
	c := New(stream, Handlers{
		Agent: "agy",
		OnLine: func(line string) {
			events = append(events, "line")
		},
		OnUsage: func(u json.RawMessage) {
			events = append(events, "usage")
			usages = append(usages, append(json.RawMessage(nil), u...))
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	info, err := c.Start(ctx, StartOptions{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	res1, err := c.Prompt(ctx, info.SessionID, "first", nil)
	if err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	if len(usages) != 2 {
		t.Fatalf("Prompt 1: expected 2 live usage_update callbacks, got %d: %s", len(usages), usages)
	}
	for i, wantUsed := range []int{1200, 3400} {
		var parsed struct {
			SessionUpdate string `json:"sessionUpdate"`
			Used          int    `json:"used"`
			Size          int    `json:"size"`
		}
		if err := json.Unmarshal(usages[i], &parsed); err != nil {
			t.Fatalf("usage[%d] unmarshal: %v", i, err)
		}
		if parsed.SessionUpdate != "usage_update" || parsed.Used != wantUsed || parsed.Size != 200000 {
			t.Fatalf("usage[%d] = %s, want sessionUpdate=usage_update used=%d size=200000", i, string(usages[i]), wantUsed)
		}
	}
	if len(res1.Usage) == 0 {
		t.Fatalf("Prompt 1: expected PromptResult.Usage to remain populated")
	}
	// Verify OnLine ran before OnUsage for each usage_update notification.
	// Expected sequence for prompt 1: line(other), line(u1), usage(u1), line(u2), usage(u2), line(resp).
	wantEvents := []string{"line", "line", "usage", "line", "usage", "line"}
	if len(events) != len(wantEvents) {
		t.Fatalf("Prompt 1 events = %v, want %v", events, wantEvents)
	}
	for i := range wantEvents {
		if events[i] != wantEvents[i] {
			t.Fatalf("Prompt 1 event[%d] = %q, want %q (all=%v)", i, events[i], wantEvents[i], events)
		}
	}

	// Prompt 2: no usage_update -> fallback to session/prompt result.usage.
	usages = nil
	res2, err := c.Prompt(ctx, info.SessionID, "second", nil)
	if err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	if len(usages) != 1 {
		t.Fatalf("Prompt 2: expected 1 fallback OnUsage callback, got %d", len(usages))
	}
	var fallback struct {
		InputTokens  int `json:"inputTokens"`
		OutputTokens int `json:"outputTokens"`
		TotalTokens  int `json:"totalTokens"`
	}
	if err := json.Unmarshal(usages[0], &fallback); err != nil {
		t.Fatalf("fallback usage unmarshal: %v", err)
	}
	if fallback.InputTokens != 500 || fallback.OutputTokens != 100 || fallback.TotalTokens != 600 {
		t.Fatalf("unexpected fallback usage: %s", string(usages[0]))
	}
	if string(res2.Usage) != string(usages[0]) {
		t.Fatalf("expected PromptResult.Usage %s to match fallback %s", string(res2.Usage), string(usages[0]))
	}
}

func TestSessionWiresHeadlessOnUsage(t *testing.T) {
	promptNum := 0
	stream, cleanup := startFakeACPStream(t, func(req fakeACPReq, send func(any)) {
		promptNum++
		send(map[string]any{
			"jsonrpc": "2.0",
			"method":  "session/update",
			"params": map[string]any{
				"sessionId": "sess-1",
				"update": map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": "hello"},
				},
			},
		})
		if promptNum == 1 {
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "sess-1",
					"update": map[string]any{
						"sessionUpdate": "usage_update",
						"used":          4200,
						"size":          1000000,
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"stopReason": "end_turn"},
			})
			return
		}
		send(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"stopReason": "end_turn",
				"usage": map[string]any{
					"inputTokens":  700,
					"outputTokens": 50,
				},
			},
		})
	})
	defer cleanup()

	var usages []json.RawMessage
	sess := NewSession(stream, StartOptions{}, headless.Handlers{
		OnUsage: func(u json.RawMessage) {
			usages = append(usages, append(json.RawMessage(nil), u...))
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sid, err := sess.Start(ctx)
	if err != nil || sid != "sess-1" {
		t.Fatalf("Start: sid=%q err=%v", sid, err)
	}

	// Turn 1: live usage_update via headless.Handlers.OnUsage.
	res1, err := sess.Turn(ctx, "hi", nil)
	if err != nil || !res1.Completed || res1.Text != "hello" {
		t.Fatalf("Turn 1 unexpected: res=%+v err=%v", res1, err)
	}
	if len(usages) != 1 {
		t.Fatalf("Turn 1: expected 1 OnUsage, got %d", len(usages))
	}
	var live struct {
		SessionUpdate string `json:"sessionUpdate"`
		Used          int    `json:"used"`
		Size          int    `json:"size"`
	}
	if err := json.Unmarshal(usages[0], &live); err != nil {
		t.Fatalf("Turn 1 usage unmarshal: %v", err)
	}
	if live.SessionUpdate != "usage_update" || live.Used != 4200 || live.Size != 1000000 {
		t.Fatalf("Turn 1 usage = %s, want used=4200 size=1000000", string(usages[0]))
	}

	// Turn 2: fallback session/prompt usage via headless.Handlers.OnUsage.
	usages = nil
	res2, err := sess.Turn(ctx, "hi again", nil)
	if err != nil || !res2.Completed || res2.Text != "hello" {
		t.Fatalf("Turn 2 unexpected: res=%+v err=%v", res2, err)
	}
	if len(usages) != 1 {
		t.Fatalf("Turn 2: expected 1 fallback OnUsage, got %d", len(usages))
	}
	var fb struct {
		InputTokens  int `json:"inputTokens"`
		OutputTokens int `json:"outputTokens"`
	}
	if err := json.Unmarshal(usages[0], &fb); err != nil {
		t.Fatalf("Turn 2 usage unmarshal: %v", err)
	}
	if fb.InputTokens != 700 || fb.OutputTokens != 50 {
		t.Fatalf("Turn 2 fallback usage = %s, want inputTokens=700 outputTokens=50", string(usages[0]))
	}
}

func TestPromptPreservesNativeResultAtEOF(t *testing.T) {
	for _, stopReason := range []string{"end_turn", "cancelled"} {
		t.Run(stopReason, func(t *testing.T) {
			stream, cleanup := startFakeACPStream(t, func(req fakeACPReq, send func(any)) {
				send(map[string]any{"id": req.ID, "result": map[string]any{"stopReason": stopReason}})
			})
			defer cleanup()
			c := New(stream, Handlers{})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			res, err := c.Prompt(ctx, "sess-1", "finish before exiting", func() {
				_ = stream.CloseStdin()
				// Both the result and EOF are ready before Prompt begins waiting.
				<-c.closed
			})
			if err != nil || res.StopReason != stopReason {
				t.Fatalf("Prompt = %+v, %v; want %s", res, err, stopReason)
			}
		})
	}
}
