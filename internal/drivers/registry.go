package drivers

import (
	"fmt"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/runtime"
)

type Registry struct {
	agents map[string]runtime.Agent
	order  []string
}

func NewRegistry() Registry {
	piModels := PiModels{Plan: runtime.CommandPlan{Executable: "pi", Args: []string{"--list-models"}, Agent: "pi"}}
	// Declaration order is sm's agent preference order; consumers pick the
	// first ready agent as their default.
	agents := []runtime.Agent{
		agyAgent(),
		nativeAgent("codex", "Codex CLI", "codex", CodexInstaller{}, CodexAppServerModels{}, true, NativeAuth{Command: codexPlan("login"), LogoutCommand: codexPlan("logout"), StatusCommand: codexPlan("login", "status"), ParseStatus: parseCodexAuthStatus}, CodexUsage{}),
		nativeAgent("claude", "Claude Code", "claude", ClaudeInstaller{}, ClaudeModels{}, true, NativeAuth{Command: runtime.CommandPlan{Executable: "claude", Args: []string{"auth", "login", "--claudeai"}, Agent: "claude"}, LogoutCommand: runtime.CommandPlan{Executable: "claude", Args: []string{"auth", "logout"}, Agent: "claude"}, StatusCommand: runtime.CommandPlan{Executable: "claude", Args: []string{"auth", "status", "--json"}, Agent: "claude"}, ParseStatus: parseClaudeAuthStatus}, ClaudeUsage{}),
		nativeAgent("pi", "Pi Coding Agent", "pi", PiInstaller{Package: "@earendil-works/pi-coding-agent"}, piModels, true, PiSDKAuth{ProviderAuth: ProviderAuth{NativeAuth: NativeAuth{LogoutCommand: runtime.CommandPlan{Executable: "pi", Agent: "pi"}, LogoutInstruction: "Run /logout in Pi and select the provider."}}, Models: piModels}, nil),
		{ID: "dsh", Name: "DeepSeek Harness", Binary: "dsh", Launch: NativeLaunch{Binary: "dsh"}, Models: DSHModels{}, Auth: ProviderAuth{NativeAuth: NativeAuth{Command: runtime.CommandPlan{Executable: "dsh", Args: []string{"web"}, Agent: "dsh"}, Instruction: "Open the DSH Models page and configure the provider credential there."}, Providers: DSHAuthProviders{}}, Install: NPMPackage{Package: "@deepseek-ai/dsh"}, Capabilities: []runtime.Capability{runtime.CapabilityLaunch, runtime.CapabilityAuthLogin, runtime.CapabilityAuthStatus, runtime.CapabilityModelList}},
	}
	items := make(map[string]runtime.Agent, len(agents))
	order := make([]string, 0, len(agents))
	for _, agent := range agents {
		if agent.Models != nil {
			agent.Models = Catalog{Agent: agent.ID, Driver: agent.Models}
		}
		if _, ok := agentparams.HeadlessTransport(agent.ID); ok {
			agent.Capabilities = append(agent.Capabilities, runtime.CapabilityRoute)
		}
		agent.Color = agentColors[agent.ID]
		items[agent.ID] = agent
		order = append(order, agent.ID)
	}
	return Registry{agents: items, order: order}
}

// codexPlan runs codex with the file credential store sm's S/C isolation requires.
func codexPlan(args ...string) runtime.CommandPlan {
	return runtime.CommandPlan{Executable: "codex", Args: append(agentparams.CodexFileAuthArgs(), args...), Agent: "codex"}
}

func nativeAgent(id, name, binary string, installer runtime.PackageDriver, models runtime.ModelDriver, listsModels bool, auth runtime.AuthDriver, usage runtime.UsageDriver) runtime.Agent {
	capabilities := []runtime.Capability{
		runtime.CapabilityLaunch,
		runtime.CapabilityAuthLogin,
		runtime.CapabilityModelSelect,
		runtime.CapabilityExec,
	}
	if listsModels {
		capabilities = append(capabilities, runtime.CapabilityModelList)
	}
	if auth.SupportsStatus() {
		capabilities = append(capabilities, runtime.CapabilityAuthStatus)
	}
	if auth.SupportsLogout() {
		capabilities = append(capabilities, runtime.CapabilityAuthLogout)
	}
	if usage != nil {
		capabilities = append(capabilities, runtime.CapabilityUsage)
	}
	return runtime.Agent{
		ID: id, Name: name, Binary: binary,
		Launch:       NativeLaunch{Binary: binary},
		Models:       models,
		Auth:         auth,
		Usage:        usage,
		Install:      installer,
		Capabilities: capabilities,
	}
}

func (r Registry) Get(id string) (runtime.Agent, error) {
	agent, ok := r.agents[id]
	if !ok {
		return runtime.Agent{}, fmt.Errorf("unknown agent %q", id)
	}
	return agent, nil
}

// All returns agents in sm's preference order.
func (r Registry) All() []runtime.Agent {
	items := make([]runtime.Agent, 0, len(r.order))
	for _, id := range r.order {
		items = append(items, r.agents[id])
	}
	return items
}
