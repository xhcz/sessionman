package acp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/xhcz/sessionman/internal/runtime"
)

type cancelTestWriter struct {
	buffer   bytes.Buffer
	writeErr error
}

func (w *cancelTestWriter) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.buffer.Write(p)
}

func (*cancelTestWriter) Close() error { return nil }

func TestCancelNotificationDoesNotSettleBackgroundTools(t *testing.T) {
	for _, writeErr := range []error{nil, io.ErrClosedPipe} {
		turn := newV1Turn(0, nil)
		done := turn.Reset("session", nil)
		turn.OnPromptSent(1)
		turn.Observe(`{"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"tool_call","toolCallId":"tool","status":"in_progress"}}}`)
		turn.OnPromptResponse(1, json.RawMessage(`{"stopReason":"end_turn"}`), nil)

		stdin := &cancelTestWriter{writeErr: writeErr}
		client := &Client{turn: turn, stream: runtime.NewPipeStream(stdin, strings.NewReader(""), nil, nil, nil)}
		if err := client.Cancel("session"); !errors.Is(err, writeErr) {
			t.Fatalf("cancel returned %v, want %v", err, writeErr)
		}
		if writeErr == nil && !strings.Contains(stdin.buffer.String(), "session/cancel") {
			t.Fatalf("cancel notification missing: %s", stdin.buffer.String())
		}
		select {
		case <-done:
			t.Fatalf("cancel with write error %v settled a running native tool", writeErr)
		default:
		}
	}
}

func TestNativeCancelWaitsForActiveTool(t *testing.T) {
	turn := newV1Turn(0, nil)
	done := turn.Reset("session", nil)
	turn.OnPromptSent(1)
	turn.Observe(`{"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"tool_call","toolCallId":"tool","status":"in_progress"}}}`)
	turn.OnPromptResponse(1, json.RawMessage(`{"stopReason":"cancelled"}`), nil)
	select {
	case <-done:
		t.Fatal("native cancel response settled before the active tool stopped")
	default:
	}
	turn.Observe(`{"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"tool_call_update","toolCallId":"tool","status":"cancelled"}}}`)
	select {
	case <-done:
		if got := turn.Result().StopReason; got != "cancelled" {
			t.Fatalf("stop reason = %q", got)
		}
	default:
		t.Fatal("native cancel did not settle after the active tool stopped")
	}
}
