package pirpc

import (
	"encoding/json"
	"testing"

	"github.com/xhcz/sessionman/internal/headless"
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
