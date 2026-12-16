package subagents

import (
	"slices"
	"testing"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/hooks"
	"github.com/xhcz/sessionman/internal/presets"
)

func TestLaunchPlanUnsetsParentEnvironmentForAllAgents(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SM_CONFIG_DIR", "")
	t.Setenv("SM_SESSION_DIR", "")
	t.Setenv("SM_AGENTS_DIR", "")
	t.Setenv(ExternalEventsEnv, "1")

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
				agentparams.Plan{Executable: agent, Args: []string{"--headless"}}, nil, "",
			)
			if err != nil {
				t.Fatalf("launchPlan(%s): %v", agent, err)
			}
			for _, name := range []string{hooks.SessionReportEnv, ExternalEventsEnv} {
				if !slices.Contains(plan.UnsetEnv, name) {
					t.Errorf("launchPlan(%s).UnsetEnv = %v, want %q", agent, plan.UnsetEnv, name)
				}
				if value, present := plan.Env[name]; present {
					t.Errorf("launchPlan(%s).Env reintroduces %s=%q", agent, name, value)
				}
			}
		})
	}
}
