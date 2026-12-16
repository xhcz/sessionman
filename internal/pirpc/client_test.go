package pirpc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xhcz/sessionman/internal/headless"
	"github.com/xhcz/sessionman/internal/runtime"
)

func TestObserveFiresOnUsageBeforeSettled(t *testing.T) {
	var gotUsage string
	var settledBeforeUsage bool
	c := &Client{
		h: headless.Handlers{
			OnUsage: func(u json.RawMessage) {
				gotUsage = string(u)
			},
		},
		turn: &turn{
			done: make(chan struct{}),
		},
	}

	c.observe(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input":100,"output":25,"totalTokens":125}}}`)
	if gotUsage == "" {
		t.Fatal("expected OnUsage to fire on message_end before agent_settled")
	}
	select {
	case <-c.turn.done:
		settledBeforeUsage = true
	default:
	}
	if settledBeforeUsage {
		t.Fatal("expected turn not settled yet when OnUsage fired")
	}
	c.observe(`{"type":"agent_settled"}`)
}

func TestObserveNativeAbortPreservesPartialOutputAndErrors(t *testing.T) {
	for _, tc := range []struct {
		stopReason, failure string
	}{
		{"aborted", ""},
		{"error", "backend rejected request"},
	} {
		active := &turn{done: make(chan struct{})}
		c := &Client{turn: active}
		c.observe(`{"type":"message_end","message":{"role":"assistant","stopReason":"` + tc.stopReason + `","errorMessage":"backend rejected request","content":[{"type":"text","text":"partial"}]}}`)
		c.observe(`{"type":"agent_settled","aborted":true}`)
		got := active.res
		if !got.Cancelled || got.Completed || got.Failure != tc.failure || got.Text != "partial" {
			t.Fatalf("result for %s: %+v", tc.stopReason, got)
		}
	}
}

func TestLateSteerReplyDoesNotAffectNextPrompt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		requests, stdin := io.Pipe()
		stdout, responses := io.Pipe()
		defer requests.Close()
		defer stdin.Close()
		defer stdout.Close()
		defer responses.Close()
		client := New(runtime.NewPipeStream(stdin, stdout, nil, nil, nil), "", headless.Handlers{})
		decoder := json.NewDecoder(requests)
		encoder := json.NewEncoder(responses)
		read := func(want string) string {
			t.Helper()
			var req struct{ ID, Type string }
			if err := decoder.Decode(&req); err != nil || req.Type != want {
				t.Fatalf("request = %+v, %v; want %s", req, err, want)
			}
			return req.ID
		}
		respond := func(id, command, disposition string) {
			t.Helper()
			if err := encoder.Encode(map[string]any{
				"id": id, "type": "response", "command": command,
				"success": true, "data": map[string]string{"disposition": disposition},
			}); err != nil {
				t.Fatal(err)
			}
		}
		runTurn := func(ready func()) <-chan error {
			done := make(chan error, 1)
			go func() {
				res, err := client.Turn(t.Context(), "test", ready)
				if err == nil && !res.Completed {
					err = errors.New("turn did not complete")
				}
				done <- err
			}()
			return done
		}

		ready := make(chan struct{})
		first := runTurn(func() { close(ready) })
		firstID := read("prompt")
		respond(firstID, "prompt", "started")
		<-ready

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		steered := make(chan error, 1)
		go func() {
			_, err := client.Steer(ctx, "80% warning")
			steered <- err
		}()
		steerID := read("steer")
		if err := <-steered; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Steer error = %v; want deadline exceeded", err)
		}
		if err := encoder.Encode(map[string]string{"type": "agent_settled"}); err != nil {
			t.Fatal(err)
		}
		if err := <-first; err != nil {
			t.Fatal(err)
		}

		second := runTurn(nil)
		secondID := read("prompt")
		if firstID == "" || steerID == "" || secondID == "" || firstID == steerID || firstID == secondID || steerID == secondID {
			t.Fatalf("RPC IDs are not unique: %q, %q, %q", firstID, steerID, secondID)
		}
		respond(steerID, "steer", "queued")
		respond(firstID, "prompt", "unexpected duplicate")
		respond(secondID, "prompt", "started")
		if err := encoder.Encode(map[string]string{"type": "agent_settled"}); err != nil {
			t.Fatal(err)
		}
		if err := <-second; err != nil {
			t.Fatalf("second prompt: %v", err)
		}
	})
}
