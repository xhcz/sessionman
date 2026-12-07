package codexrpc

import (
	"encoding/json"
	"testing"

	"github.com/xhcz/sessionman/internal/headless"
)

func TestHandleNotificationFiresOnUsageBeforeTurnCompleted(t *testing.T) {
	var gotUsage string
	c := &Client{
		h: headless.Handlers{
			OnUsage: func(u json.RawMessage) {
				gotUsage = string(u)
			},
		},
		turn: &turn{
			id:   "t1",
			done: make(chan struct{}),
		},
	}

	c.observe("thread/tokenUsage/updated", json.RawMessage(`{"tokenUsage":{"last":{"inputTokens":200,"cachedInputTokens":50,"outputTokens":30,"totalTokens":230}}}`))
	if gotUsage == "" {
		t.Fatal("expected OnUsage to fire on thread/tokenUsage/updated before turn/completed")
	}
	select {
	case <-c.turn.done:
		t.Fatal("expected turn not completed yet when OnUsage fired")
	default:
	}
	c.observe("turn/completed", json.RawMessage(`{"turn":{"id":"t1","status":"completed"}}`))
}
