package drivers

import (
	"strings"
	"testing"
)

func TestRegistryInstallersDropNodeForNativeAgents(t *testing.T) {
	reg := NewRegistry()

	for _, id := range []string{"claude", "codex", "agy"} {
		agent, err := reg.Get(id)
		if err != nil {
			t.Fatalf("Get(%q): %v", id, err)
		}
		if _, isNPM := agent.Install.(NPMPackage); isNPM {
			t.Fatalf("agent %q must not use NPMPackage", id)
		}
		if _, isPi := agent.Install.(PiInstaller); isPi {
			t.Fatalf("agent %q must not use PiInstaller", id)
		}
	}

	piAgent, err := reg.Get("pi")
	if err != nil {
		t.Fatalf("Get(pi): %v", err)
	}
	if _, ok := piAgent.Install.(PiInstaller); !ok {
		t.Fatalf("pi should use PiInstaller, got %T", piAgent.Install)
	}
}

func TestClaudeInstallPlan(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		plan, err := claudeInstallPlan("", platform)
		if err != nil {
			t.Fatalf("%s empty version: %v", platform, err)
		}
		if plan.Executable != "bash" {
			t.Fatalf("%s expected bash, got %q", platform, plan.Executable)
		}
		if len(plan.Args) != 2 || plan.Args[0] != "-c" || !strings.Contains(plan.Args[1], "https://claude.ai/install.sh") {
			t.Fatalf("%s unexpected args: %#v", platform, plan.Args)
		}
		if strings.Contains(plan.Args[1], "npm") {
			t.Fatalf("%s claude installer must not reference npm", platform)
		}

		pinned, err := claudeInstallPlan("2.1.100", platform)
		if err != nil {
			t.Fatalf("%s pinned version: %v", platform, err)
		}
		if len(pinned.Args) != 4 || pinned.Args[2] != "_" || pinned.Args[3] != "2.1.100" {
			t.Fatalf("%s unexpected pinned args: %#v", platform, pinned.Args)
		}
	}

	winPlan, err := claudeInstallPlan("", "windows")
	if err != nil {
		t.Fatalf("windows empty version: %v", err)
	}
	if winPlan.Executable != "powershell" {
		t.Fatalf("windows expected powershell, got %q", winPlan.Executable)
	}
	if len(winPlan.Args) < 4 || !strings.Contains(winPlan.Args[len(winPlan.Args)-1], "https://claude.ai/install.ps1") {
		t.Fatalf("windows unexpected args: %#v", winPlan.Args)
	}

	winPinned, err := claudeInstallPlan("2.1.100", "windows")
	if err != nil {
		t.Fatalf("windows pinned version: %v", err)
	}
	if !strings.Contains(winPinned.Args[len(winPinned.Args)-1], "'2.1.100'") {
		t.Fatalf("windows pinned script missing version: %q", winPinned.Args[len(winPinned.Args)-1])
	}

	if _, err := claudeInstallPlan("1.0.0; rm -rf /", "darwin"); err == nil {
		t.Fatalf("expected error for invalid claude version")
	}
}

func TestCodexInstallPlan(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		plan, err := codexInstallPlan("", platform)
		if err != nil {
			t.Fatalf("%s empty version: %v", platform, err)
		}
		if plan.Executable != "sh" {
			t.Fatalf("%s expected sh, got %q", platform, plan.Executable)
		}
		if len(plan.Args) != 2 || !strings.Contains(plan.Args[1], "https://chatgpt.com/codex/install.sh") {
			t.Fatalf("%s unexpected args: %#v", platform, plan.Args)
		}
		if plan.Env["CODEX_NON_INTERACTIVE"] != "1" {
			t.Fatalf("%s expected CODEX_NON_INTERACTIVE=1, got %#v", platform, plan.Env)
		}
		if strings.Contains(plan.Args[1], "npm") {
			t.Fatalf("%s codex installer must not reference npm", platform)
		}

		pinned, err := codexInstallPlan("0.114.0", platform)
		if err != nil {
			t.Fatalf("%s pinned version: %v", platform, err)
		}
		if pinned.Env["CODEX_RELEASE"] != "0.114.0" {
			t.Fatalf("%s expected CODEX_RELEASE=0.114.0, got %#v", platform, pinned.Env)
		}
	}

	winPlan, err := codexInstallPlan("0.114.0", "windows")
	if err != nil {
		t.Fatalf("windows pinned version: %v", err)
	}
	if winPlan.Executable != "powershell" {
		t.Fatalf("windows expected powershell, got %q", winPlan.Executable)
	}
	if !strings.Contains(winPlan.Args[len(winPlan.Args)-1], "https://chatgpt.com/codex/install.ps1") {
		t.Fatalf("windows unexpected args: %#v", winPlan.Args)
	}
	if winPlan.Env["CODEX_RELEASE"] != "0.114.0" || winPlan.Env["CODEX_NON_INTERACTIVE"] != "1" {
		t.Fatalf("windows unexpected env: %#v", winPlan.Env)
	}

	if _, err := codexInstallPlan("bad version", "windows"); err == nil {
		t.Fatalf("expected error for invalid codex version")
	}
}

func TestPiInstallPlanBootstrapsNodeOnDemand(t *testing.T) {
	unixPlan, err := piInstallPlan("@earendil-works/pi-coding-agent", "1.4.0", "darwin")
	if err != nil {
		t.Fatalf("darwin pi plan: %v", err)
	}
	if unixPlan.Executable != "sh" {
		t.Fatalf("darwin expected sh, got %q", unixPlan.Executable)
	}
	unixScript := unixPlan.Args[1]
	for _, want := range []string{"command -v npm", "https://nodejs.org/dist/latest-v22.x", "SHASUMS256.txt", "@earendil-works/pi-coding-agent@1.4.0"} {
		if !strings.Contains(unixScript, want) {
			t.Fatalf("darwin pi script missing %q", want)
		}
	}

	winPlan, err := piInstallPlan("@earendil-works/pi-coding-agent", "", "windows")
	if err != nil {
		t.Fatalf("windows pi plan: %v", err)
	}
	if winPlan.Executable != "powershell" {
		t.Fatalf("windows expected powershell, got %q", winPlan.Executable)
	}
	winScript := winPlan.Args[len(winPlan.Args)-1]
	for _, want := range []string{"Get-Command npm", "https://nodejs.org/dist/latest-v22.x", "SHASUMS256.txt", "Expand-Archive", "@earendil-works/pi-coding-agent"} {
		if !strings.Contains(winScript, want) {
			t.Fatalf("windows pi script missing %q", want)
		}
	}

	if _, err := piInstallPlan("@earendil-works/pi-coding-agent", "1.0.0;echo pwn", "linux"); err == nil {
		t.Fatalf("expected error for invalid pi version")
	}
}
