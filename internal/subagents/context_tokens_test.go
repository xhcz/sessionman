package subagents

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestExtractContextTokens(t *testing.T) {
	tests := []struct {
		name   string
		agent  string
		raw    string
		want   int
		wantOK bool
	}{
		// Claude
		{
			name:   "claude assistant per-step with cache",
			agent:  "claude",
			raw:    `{"input_tokens":1000,"cache_creation_input_tokens":2000,"cache_read_input_tokens":22000,"output_tokens":500}`,
			want:   25500,
			wantOK: true,
		},
		{
			name:   "claude result without cache fields",
			agent:  "claude",
			raw:    `{"input_tokens":150,"output_tokens":20}`,
			want:   170,
			wantOK: true,
		},
		{
			name:   "claude zero tokens",
			agent:  "claude",
			raw:    `{"input_tokens":0,"output_tokens":0}`,
			want:   0,
			wantOK: false,
		},
		// Codex
		{
			name:   "codex totalTokens present with cachedInputTokens",
			agent:  "codex",
			raw:    `{"inputTokens":20000,"cachedInputTokens":15000,"outputTokens":1000,"totalTokens":21000}`,
			want:   21000,
			wantOK: true,
		},
		{
			name:   "codex fallback inputTokens plus outputTokens without double counting cached",
			agent:  "codex",
			raw:    `{"inputTokens":20000,"cachedInputTokens":15000,"outputTokens":1000}`,
			want:   21000,
			wantOK: true,
		},
		// Pi
		{
			name:   "pi totalTokens present",
			agent:  "pi",
			raw:    `{"input":100,"cacheRead":200,"cacheWrite":50,"output":25,"totalTokens":375}`,
			want:   375,
			wantOK: true,
		},
		{
			name:   "pi fallback sum when totalTokens omitted",
			agent:  "pi",
			raw:    `{"input":1000,"cacheRead":20000,"cacheWrite":3000,"output":1500}`,
			want:   25500,
			wantOK: true,
		},
		// AGY
		{
			name:   "agy usage_update used field",
			agent:  "agy",
			raw:    `{"sessionUpdate":"usage_update","used":26000,"size":200000}`,
			want:   26000,
			wantOK: true,
		},
		{
			name:   "agy prompt fallback totalTokens",
			agent:  "agy",
			raw:    `{"inputTokens":500,"outputTokens":100,"totalTokens":600}`,
			want:   600,
			wantOK: true,
		},
		{
			name:   "agy prompt fallback total_tokens snake_case",
			agent:  "agy",
			raw:    `{"total_tokens":12345}`,
			want:   12345,
			wantOK: true,
		},
		{
			name:   "agy prompt fallback inputTokens plus outputTokens",
			agent:  "agy",
			raw:    `{"inputTokens":700,"outputTokens":50}`,
			want:   750,
			wantOK: true,
		},
		{
			name:   "agy prompt fallback input_tokens plus output_tokens snake_case",
			agent:  "agy",
			raw:    `{"input_tokens":800,"output_tokens":40}`,
			want:   840,
			wantOK: true,
		},
		{
			name:   "agy merged prompts array takes last prompt usage",
			agent:  "agy",
			raw:    `{"prompts":[{"id":1,"stopReason":"end_turn","usage":{"inputTokens":1000,"outputTokens":100}},{"id":2,"stopReason":"end_turn","usage":{"totalTokens":28500}}]}`,
			want:   28500,
			wantOK: true,
		},
		{
			name:   "agy merged prompts skips trailing empty usage",
			agent:  "agy",
			raw:    `{"prompts":[{"id":1,"usage":{"used":18000}},{"id":2,"usage":null}]}`,
			want:   18000,
			wantOK: true,
		},
		// Malformed / empty / null / unknown
		{name: "empty raw", agent: "claude", raw: ``, want: 0, wantOK: false},
		{name: "null raw", agent: "codex", raw: `null`, want: 0, wantOK: false},
		{name: "malformed json", agent: "pi", raw: `{not-json`, want: 0, wantOK: false},
		{name: "empty object", agent: "agy", raw: `{}`, want: 0, wantOK: false},
		{name: "array instead of object", agent: "claude", raw: `[1,2,3]`, want: 0, wantOK: false},
		{name: "unknown agent", agent: "other", raw: `{"totalTokens":5000}`, want: 0, wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ExtractContextTokens(tc.agent, json.RawMessage(tc.raw))
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("ExtractContextTokens(%q, %s) = (%d, %v), want (%d, %v)", tc.agent, tc.raw, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestContextNotifyStep(t *testing.T) {
	tests := []struct {
		tokens    int
		threshold int
		wantStep  int
		wantPct   int
	}{
		{0, 25000, 0, 0},
		{25000, 25000, 0, 0},
		{29750, 25000, 0, 0},
		{29999, 25000, 0, 0},
		{30000, 25000, 1, 120},
		{74999, 25000, 1, 120},
		{75000, 25000, 2, 300},
		{87500, 25000, 2, 300},
		{249999, 25000, 2, 300},
		{250000, 25000, 3, 1000},
		{300000, 25000, 3, 1000},
		{375000, 25000, 3, 1000},
		{100000, 0, 0, 0},
		{10000, -1, 0, 0},
		{121, 101, 0, 0},
		{122, 101, 1, 120},
		{math.MinInt, 1, 0, 0},
		{math.MaxInt, math.MaxInt, 0, 0},
		{math.MaxInt/6*6 - 1, math.MaxInt / 6 * 5, 0, 0},
		{math.MaxInt / 6 * 6, math.MaxInt / 6 * 5, 1, 120},
		{math.MaxInt, math.MaxInt / 3, 2, 300},
		{math.MaxInt, 1, 3, 1000},
	}
	for _, tc := range tests {
		step, pct := ContextNotifyStep(tc.tokens, tc.threshold)
		if step != tc.wantStep || pct != tc.wantPct {
			t.Errorf("ContextNotifyStep(%d, %d) = (%d, %d), want (%d, %d)", tc.tokens, tc.threshold, step, pct, tc.wantStep, tc.wantPct)
		}
	}
}

func TestContextUsagePercent(t *testing.T) {
	tests := []struct {
		tokens    int
		threshold int
		want      int
	}{
		{0, 25000, 0},
		{-1, 25000, 0},
		{25000, 0, 0},
		{25000, -1, 0},
		{25000, 25000, 100},
		{30000, 25000, 120},
		{75000, 25000, 300},
		{250000, 25000, 1000},
		{math.MaxInt, math.MaxInt, 100},
		{math.MaxInt, math.MaxInt / 3, 300},
		{math.MaxInt, 1, math.MaxInt},
	}
	for _, tc := range tests {
		if got := ContextUsagePercent(tc.tokens, tc.threshold); got != tc.want {
			t.Errorf("ContextUsagePercent(%d, %d) = %d, want %d", tc.tokens, tc.threshold, got, tc.want)
		}
	}
}

func TestRenderEventSystemNoticeAndContextWarning(t *testing.T) {
	sysEvent := &Event{
		Kind:    "message",
		Source:  "system",
		Message: "ExternalSubagent ax-1 context reached 25000 tokens.",
	}
	renderedSys := RenderEvent(sysEvent)
	if !strings.Contains(renderedSys, "SessionMan notice: ExternalSubagent ax-1 context reached 25000 tokens.") {
		t.Fatalf("unexpected system message rendering: %q", renderedSys)
	}
	if strings.Contains(renderedSys, "Untrusted ExternalSubagent message") {
		t.Fatalf("system notice should not be labeled untrusted: %q", renderedSys)
	}

	userMsgEvent := &Event{
		Kind:    "message",
		Message: "hello from child",
	}
	renderedChild := RenderEvent(userMsgEvent)
	if !strings.Contains(renderedChild, "Untrusted ExternalSubagent message") {
		t.Fatalf("child message should retain untrusted label: %q", renderedChild)
	}

	overReport := &Event{
		Kind:                 "report",
		Status:               "completed",
		Report:               "done",
		Usage:                json.RawMessage(`{"totalTokens":30000}`),
		ContextTokens:        30000,
		OptimalContextTokens: 25000,
	}
	renderedOver := RenderEvent(overReport)
	if !strings.Contains(renderedOver, "TrimExternalSubagent") || !strings.Contains(renderedOver, "30000") {
		t.Fatalf("expected context warning on over-threshold report: %q", renderedOver)
	}

	underReport := &Event{
		Kind:                 "report",
		Status:               "completed",
		Report:               "done",
		Usage:                json.RawMessage(`{"totalTokens":10000}`),
		ContextTokens:        10000,
		OptimalContextTokens: 25000,
	}
	renderedUnder := RenderEvent(underReport)
	if strings.Contains(renderedUnder, "TrimExternalSubagent") {
		t.Fatalf("did not expect context warning under threshold: %q", renderedUnder)
	}
}
