package agentparams

import (
	"slices"
	"strings"
	"testing"
)

func TestMinimumClaude(t *testing.T) {
	plan, err := Build("claude", Stream, Request{Minimum: true, Mode: ModeYolo})
	if err != nil {
		t.Fatalf("Build claude --minimum: %v", err)
	}
	wantToolsIdx := slices.Index(plan.Args, "--tools")
	if wantToolsIdx < 0 || wantToolsIdx+1 >= len(plan.Args) || plan.Args[wantToolsIdx+1] != "Bash,Read,Edit,Write,Glob,Grep,Agent" {
		t.Fatalf("claude --minimum args = %v, want --tools Bash,Read,Edit,Write,Glob,Grep,Agent", plan.Args)
	}
	for _, forbidden := range []string{"--setting-sources", "--disable-slash-commands", "--bare"} {
		if slices.Contains(plan.Args, forbidden) {
			t.Fatalf("claude --minimum must not pass %s (would drop mounted skills/auth): %v", forbidden, plan.Args)
		}
	}
	if _, err := Build("claude", Stream, Request{Minimum: true, Flags: []string{"--tools", "Read"}}); err == nil {
		t.Fatalf("expected conflict between --minimum and explicit --tools")
	}
}

func TestMinimumAgy(t *testing.T) {
	plan, err := Build("agy", ACP, Request{Minimum: true, Mode: ModeYolo})
	if err != nil {
		t.Fatalf("Build agy ACP --minimum: %v", err)
	}
	if !slices.Contains(plan.Args, "--include-default-customizations=false") {
		t.Fatalf("agy ACP --minimum args = %v, want --include-default-customizations=false", plan.Args)
	}
	idx := slices.Index(plan.Args, "--agent")
	if idx < 0 || idx+1 >= len(plan.Args) || plan.Args[idx+1] != AgyMinimumAgentName {
		t.Fatalf("agy ACP --minimum args = %v, want --agent %s", plan.Args, AgyMinimumAgentName)
	}

	mcp := MCPConfig{Servers: map[string]MCPServer{"route": {Command: "router"}}}
	for _, transport := range []Transport{ACP, Interactive, Exec} {
		request := Request{Minimum: true, MCP: mcp}
		mounted, err := Build("agy", transport, request)
		if err != nil || !slices.Contains(mounted.Args, AgyMinimumName(true)) {
			t.Fatalf("AGY %s with MCP = %+v: %v", transport, mounted, err)
		}
	}

	// Combining UserConfig=false with Minimum must not duplicate --include-default-customizations=false.
	f := false
	combined, err := Build("agy", ACP, Request{Minimum: true, UserConfig: &f})
	if err != nil {
		t.Fatalf("Build agy ACP --minimum + user_config=false: %v", err)
	}
	count := 0
	for _, a := range combined.Args {
		if a == "--include-default-customizations=false" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected single --include-default-customizations=false, got %d in %v", count, combined.Args)
	}

	if _, err := Build("agy", ACP, Request{Minimum: true, Flags: []string{"--agent", "custom"}}); err == nil {
		t.Fatalf("expected conflict between --minimum and explicit --agent")
	}
}

func TestMinimumPi(t *testing.T) {
	plan, err := Build("pi", RPC, Request{Minimum: true, Model: "openai/gpt-5"})
	if err != nil {
		t.Fatalf("Build pi RPC --minimum: %v", err)
	}
	idx := slices.Index(plan.Args, "--tools")
	if idx < 0 || idx+1 >= len(plan.Args) || plan.Args[idx+1] != "read,bash,edit,write" {
		t.Fatalf("pi --minimum args = %v, want --tools read,bash,edit,write", plan.Args)
	}
	if !slices.Contains(plan.Args, "--no-prompt-templates") || !slices.Contains(plan.Args, "--no-themes") {
		t.Fatalf("pi --minimum args = %v, want --no-prompt-templates and --no-themes", plan.Args)
	}
	if slices.Contains(plan.Args, "--no-skills") || slices.Contains(plan.Args, "--no-extensions") {
		t.Fatalf("pi --minimum must preserve skills and extensions: %v", plan.Args)
	}
	if _, err := Build("pi", RPC, Request{Minimum: true, Flags: []string{"--tools", "read"}}); err == nil {
		t.Fatalf("expected conflict between --minimum and explicit --tools")
	}
}

func TestMinimumCodex(t *testing.T) {
	plan, err := Build("codex", AppServer, Request{Minimum: true, Mode: ModeYolo})
	if err != nil {
		t.Fatalf("Build codex app-server --minimum: %v", err)
	}
	cfg, ok := plan.Params["config"].(map[string]any)
	if !ok {
		t.Fatalf("codex app-server --minimum missing config map: %#v", plan.Params)
	}
	if cfg["web_search"] != "disabled" {
		t.Fatalf("codex web_search = %#v, want disabled", cfg["web_search"])
	}
	features, ok := cfg["features"].(map[string]any)
	if !ok {
		t.Fatalf("codex features missing: %#v", cfg)
	}
	for _, f := range codexMinimumDisabledFeatures {
		if v, exists := features[f]; !exists || v != false {
			t.Fatalf("codex feature %q = %#v (exists=%v), want false", f, v, exists)
		}
	}
	for _, kept := range []string{"multi_agent", "multi_agent_v2"} {
		if _, exists := features[kept]; exists {
			t.Fatalf("codex --minimum should keep native subagent feature %q enabled, got %#v", kept, features)
		}
	}

	execPlan, err := Build("codex", Exec, Request{Minimum: true})
	if err != nil {
		t.Fatalf("Build codex exec --minimum: %v", err)
	}
	joined := strings.Join(execPlan.Args, " ")
	if !strings.Contains(joined, `-c web_search="disabled"`) || !strings.Contains(joined, `-c features.browser_use=false`) {
		t.Fatalf("codex exec --minimum args = %v", execPlan.Args)
	}
	if _, err := Build("codex", AppServer, Request{Minimum: true, Flags: []string{"-c", `web_search="live"`}}); err == nil {
		t.Fatalf("expected conflict between --minimum and explicit -c web_search")
	}
}

func TestMinimumDSHUnsupported(t *testing.T) {
	if _, err := Build("dsh", Interactive, Request{Minimum: true}); err == nil {
		t.Fatalf("expected dsh --minimum to return unsupported error")
	}
}
