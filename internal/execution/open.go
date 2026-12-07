// Package execution opens the headless.Session for an agent's native protocol plan.
package execution

import (
	"fmt"
	"path/filepath"
	"slices"

	"github.com/xhcz/sessionman/internal/acp"
	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/claudestream"
	"github.com/xhcz/sessionman/internal/codexrpc"
	"github.com/xhcz/sessionman/internal/headless"
	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/pirpc"
	"github.com/xhcz/sessionman/internal/runtime"
)

func Open(agent string, stream *runtime.Stream, plan agentparams.Plan, h headless.Handlers) (headless.Session, error) {
	switch agent {
	case "claude":
		return claudestream.New(stream, plan.Session, h), nil
	case "codex":
		return codexrpc.New(stream, codexrpc.Options{Params: plan.Params, Resume: plan.Session, HooksFile: generatedCodexHooks()}, h), nil
	case "agy":
		return acp.NewSession(stream, acp.StartOptions{
			SessionID: plan.Session, Params: plan.Params, SystemPrompt: plan.SystemPrompt, Model: plan.Model, Effort: plan.Effort,
		}, h), nil
	case "pi":
		return pirpc.New(stream, plan.Model, h), nil
	}
	return nil, fmt.Errorf("%s has no headless execution path", agent)
}

func generatedCodexHooks() string {
	ad := nativedirs.Cached("codex")
	if ad == nil || !slices.Contains(ad.Generated, "hooks.json") {
		return ""
	}
	return filepath.Join(ad.GenHome, "hooks.json")
}
