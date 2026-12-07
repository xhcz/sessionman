package subagents

import (
	"slices"
	"testing"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/hooks"
	"github.com/xhcz/sessionman/internal/presets"
)

func TestLaunchPlanUnsetsSessionReportForAllAgents(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SM_CONFIG_DIR", "")
	t.Setenv("SM_SESSION_DIR", "")
	t.Setenv("SM_AGENTS_DIR", "")

	noUnified := false
	for _, agent := range []string{"agy", "claude", "codex", "pi"} {
		t.Run(agent, func(t *testing.T) {
			d := &Daemon{
				Home: home,
				Dir:  t.TempDir(),
				agent: &ExternalSubagentState{
					ID:  "sub-" + agent,
					Cwd: cwd,
					Option: presets.Preset{
						Agent:         agent,
						UnifiedConfig: &noUnified,
					},
				},
			}
			plan, _, err := d.launchPlan(
				agentparams.Request{Cwd: cwd},
				agentparams.Plan{Executable: agent, Args: []string{"--headless"}},
			)
			if err != nil {
				t.Fatalf("launchPlan(%s): %v", agent, err)
			}
			if !slices.Contains(plan.UnsetEnv, hooks.SessionReportEnv) {
				t.Fatalf("launchPlan(%s).UnsetEnv = %v, want %q", agent, plan.UnsetEnv, hooks.SessionReportEnv)
			}
		})
	}
}
