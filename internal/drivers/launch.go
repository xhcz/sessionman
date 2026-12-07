package drivers

import (
	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/runtime"
)

type NativeLaunch struct {
	Binary string
}

func (d NativeLaunch) PlanRun(request runtime.RunRequest) (runtime.CommandPlan, error) {
	return Plan(d.Binary, agentparams.Interactive, request)
}
