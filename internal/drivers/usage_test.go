package drivers

import (
	"encoding/json"
	"testing"
)

func TestParseClaudeUsageOutput(t *testing.T) {
	type window struct {
		name, period, reset string
		used, remaining     float64
	}
	const sessionReset = "Dec 15 at 10:50am (America/Los_Angeles)"
	const weeklyReset = "Dec 17 at 5am (America/Los_Angeles)"
	tests := []struct {
		name   string
		result string
		want   []window
	}{
		{
			name:   "legacy without reset",
			result: "Current week (all models): 12% used",
			want:   []window{{"Current week (all models)", "weekly", "", 12, 88}},
		},
		{
			name:   "legacy with reset",
			result: "Current session: 12% used · resets " + sessionReset,
			want:   []window{{"Current session", "5h", sessionReset, 12, 88}},
		},
		{
			name: "Claude Code 2.1.347",
			result: `You are currently using your subscription to power your Claude Code usage

Current session: 0% used · 32m of 5h · resets Dec 15 at 10:50am (America/Los_Angeles)
Current week (all models): 12% used · day 6 of 7 · resets Dec 17 at 5am (America/Los_Angeles)

What's contributing to your usage?
Approximate · sessions on this machine only · shares overlap

Last 7d · 459 requests · 10 sessions
  71%  Check which models your subagents use · share covers whole sessions, not only subagents
  52%  Start fresh when you switch tasks · run /clear
  Top subagents: Explore 3%, general-purpose 1%`,
			want: []window{
				{"Current session", "5h", sessionReset, 0, 100},
				{"Current week (all models)", "weekly", weeklyReset, 12, 88},
			},
		},
		{
			name: "additional fields",
			result: "Current session: 12% used · 32m of 5h · status: active · resets " + sessionReset +
				"\nCurrent week (all models): 12% used · day 6 of 7 · status: active",
			want: []window{
				{"Current session", "5h", sessionReset, 12, 88},
				{"Current week (all models)", "weekly", "", 12, 88},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload, err := json.Marshal(map[string]string{"subtype": "success", "result": tt.result})
			if err != nil {
				t.Fatal(err)
			}
			report, err := parseClaudeUsageOutput(string(payload))
			if err != nil {
				t.Fatal(err)
			}
			if report.Agent != "claude" || !report.Supported || len(report.Groups) != 1 || report.Groups[0].Name != "Claude" {
				t.Fatalf("unexpected report: %+v", report)
			}
			got := report.Groups[0].Windows
			if len(got) != len(tt.want) {
				t.Fatalf("got %d windows, want %d: %+v", len(got), len(tt.want), got)
			}
			for i, want := range tt.want {
				w := got[i]
				if w.UsedPercent == nil || w.RemainingPercent == nil {
					t.Fatalf("window %d missing percentages: %+v", i, w)
				}
				actual := window{w.Name, w.Window, w.ResetsAt, *w.UsedPercent, *w.RemainingPercent}
				if actual != want {
					t.Errorf("window %d = %+v, want %+v", i, actual, want)
				}
			}
		})
	}
}
