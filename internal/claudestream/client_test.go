package claudestream

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/xhcz/sessionman/internal/headless"
)

func TestObserveLineFiresOnUsageOnResult(t *testing.T) {
	var gotUsage string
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

	c.observe(`{"type":"result","subtype":"success","is_error":false,"result":"ok","usage":{"input_tokens":150,"output_tokens":20}}`)
	if gotUsage == "" {
		t.Fatal("expected OnUsage to fire on result")
	}
}

func TestObserveAssistantUsageFiresPerStepAndSkipsCumulativeResult(t *testing.T) {
	var usages []string
	c := &Client{
		h: headless.Handlers{
			OnUsage: func(u json.RawMessage) {
				usages = append(usages, string(u))
			},
		},
		turn: &turn{
			done: make(chan struct{}),
		},
	}

	step1 := `{"input_tokens":100,"cache_creation_input_tokens":20,"cache_read_input_tokens":300,"output_tokens":40}`
	step2 := `{"input_tokens":120,"cache_creation_input_tokens":0,"cache_read_input_tokens":460,"output_tokens":55}`
	cum := `{"input_tokens":220,"cache_creation_input_tokens":20,"cache_read_input_tokens":760,"output_tokens":95}`

	c.observe(`{"type":"assistant","message":{"role":"assistant","usage":` + step1 + `}}`)
	c.observe(`{"type":"assistant","message":{"role":"assistant","usage":null}}`)
	c.observe(`{"type":"assistant","message":{"role":"assistant","usage":` + step2 + `}}`)
	if len(usages) != 2 {
		t.Fatalf("expected 2 live OnUsage calls before result, got %d: %v", len(usages), usages)
	}
	if usages[0] != step1 || usages[1] != step2 {
		t.Fatalf("unexpected per-step usages: got %v", usages)
	}

	c.observe(`{"type":"result","subtype":"success","is_error":false,"result":"done","usage":` + cum + `}`)
	if len(usages) != 2 {
		t.Fatalf("expected result not to re-fire OnUsage after assistant usage, got %d calls: %v", len(usages), usages)
	}
	if string(c.turn.res.Usage) != cum {
		t.Fatalf("expected TurnResult.Usage to preserve result.usage %s, got %s", cum, string(c.turn.res.Usage))
	}
}

func TestObserveAssistantNullUsageFallsBackToResult(t *testing.T) {
	var usages []string
	c := &Client{
		h: headless.Handlers{
			OnUsage: func(u json.RawMessage) {
				usages = append(usages, string(u))
			},
		},
		turn: &turn{
			done: make(chan struct{}),
		},
	}

	c.observe(`{"type":"assistant","message":{"role":"assistant","usage":null}}`)
	c.observe(`{"type":"assistant","message":{"role":"assistant"}}`)
	if len(usages) != 0 {
		t.Fatalf("expected no OnUsage for null/missing assistant usage, got %v", usages)
	}

	resUsage := `{"input_tokens":150,"output_tokens":20}`
	c.observe(`{"type":"result","subtype":"success","is_error":false,"result":"ok","usage":` + resUsage + `}`)
	if len(usages) != 1 || usages[0] != resUsage {
		t.Fatalf("expected fallback OnUsage %s, got %v", resUsage, usages)
	}
}

func TestObserveResetsAssistantUsageOnNewTurn(t *testing.T) {
	var usages []string
	c := &Client{
		h: headless.Handlers{
			OnUsage: func(u json.RawMessage) {
				usages = append(usages, string(u))
			},
		},
		turn: &turn{
			done: make(chan struct{}),
		},
	}

	c.observe(`{"type":"system","subtype":"init","session_id":"sess-1"}`)
	c.observe(`{"type":"assistant","message":{"usage":{"input_tokens":100,"output_tokens":10}}}`)
	c.observe(`{"type":"result","subtype":"success","is_error":false,"result":"r1","usage":{"input_tokens":100,"output_tokens":10}}`)
	if len(usages) != 1 {
		t.Fatalf("turn 1: expected 1 OnUsage call, got %d", len(usages))
	}

	// Follow-up sub-turn starts with system/init and has only a result event.
	c.observe(`{"type":"system","subtype":"init","session_id":"sess-1"}`)
	c.observe(`{"type":"result","subtype":"success","is_error":false,"result":"r2","usage":{"input_tokens":200,"output_tokens":20}}`)
	if len(usages) != 2 {
		t.Fatalf("turn 2: expected fallback OnUsage after reset, got %d: %v", len(usages), usages)
	}
}

func TestInterruptRequestDoesNotOverrideNativeResult(t *testing.T) {
	for _, tc := range []struct {
		result               string
		completed, cancelled bool
		failure              string
	}{
		{`{"type":"result","subtype":"success","result":"done"}`, true, false, ""},
		{`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["backend rejected request"]}`, false, false, "backend rejected request"},
		{`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["Interrupted by user"]}`, false, true, ""},
	} {
		c := &Client{turn: &turn{done: make(chan struct{}), interruptRequested: true}, grace: time.Hour}
		c.observe(tc.result)
		c.mu.Lock()
		c.stopTimerLocked()
		got := c.turn.res
		c.mu.Unlock()
		if got.Completed != tc.completed || got.Cancelled != tc.cancelled || got.Failure != tc.failure {
			t.Fatalf("result for %s: %+v", tc.result, got)
		}
	}
}
