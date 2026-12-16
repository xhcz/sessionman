package drivers

import (
	"fmt"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/runtime"
)

func Plan(agent string, transport agentparams.Transport, request agentparams.Request) (runtime.CommandPlan, error) {
	if err := nativedirs.CachedError(agent); err != nil {
		return runtime.CommandPlan{}, err
	}
	var ad *nativedirs.AgentDirs
	if agent == "agy" {
		var err error
		ad, err = nativedirs.ResolveAgyLaunch(nativedirs.FromEnv(), request, transport)
		if err != nil {
			return runtime.CommandPlan{}, err
		}
		request.MCP = ad.MCP
	} else {
		request.MCP = nativedirs.MountedMCP(agent, request.MCP, nativedirs.Cached(agent))
	}
	return PlanWithDirs(agent, transport, request, ad)
}

func PlanWithDirs(agent string, transport agentparams.Transport, request agentparams.Request, ad *nativedirs.AgentDirs) (runtime.CommandPlan, error) {
	plan, err := agentparams.Build(agent, transport, request)
	if err != nil {
		return runtime.CommandPlan{}, err
	}
	if len(plan.Params) > 0 {
		return runtime.CommandPlan{}, fmt.Errorf("%s %s requires a native protocol session", agent, transport)
	}
	env := plan.Env
	if agent == "agy" && plan.SystemPrompt != "" {
		env = map[string]string{"SM_AGY_SYSTEM_PROMPT": plan.SystemPrompt}
	}
	return runtime.CommandPlan{Executable: agent, Args: plan.Args, ClaudeMCP: plan.ClaudeMCP, NativeDirs: ad, Cwd: request.Cwd, Agent: agent, Env: env}, nil
}
