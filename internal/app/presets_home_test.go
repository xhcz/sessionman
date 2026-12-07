package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhcz/sessionman/internal/drivers"
	"github.com/xhcz/sessionman/internal/hooks"
	"github.com/xhcz/sessionman/internal/presets"
	"github.com/xhcz/sessionman/internal/runtime"
	"github.com/xhcz/sessionman/internal/sessions"
)

func newPresetTestApp(t *testing.T, home, input string) (App, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	t.Setenv("SM_SUBAGENT_HOME", home)
	var stdout, stderr bytes.Buffer
	application := App{
		Registry: drivers.NewRegistry(),
		Hooks:    hooks.Service{Home: home},
		Sessions: sessions.Service{HomeDir: home},
		Runner:   &fakeResumeRunner{},
		Stdin:    strings.NewReader(input),
		Stdout:   &stdout,
		Stderr:   &stderr,
		Output:   OutputText,
	}
	return application, &stdout, &stderr
}

func TestPresetInteractiveCRUDOptimalContextTokens(t *testing.T) {
	home := t.TempDir()
	// Ensure no native agent binaries interfere with model listing (falls back to manual model ID).
	t.Setenv("PATH", t.TempDir())
	t.Setenv("SM_CLI_INSTALL_ROOT", "")

	// 1. Create preset via wizardCreate, verify default 25000 (default) in review,
	//    press Back -> Optimal context tokens -> test invalid input then "40k" -> Save.
	// Flow:
	//   askAgent: "\r" (selects claude, index 0)
	//   askModel: "sonnet\n"
	//   askEffort: "\r" (native default)
	//   askMode: "\r" (yolo default)
	//   askName: "ctx-test\n"
	//   askDescription: "Context config test\n"
	//   review actions ["Save and start", "Save", "Back", "Cancel"]: "jj\r" -> Back
	//   changeField (wizardCreate) fields:
	//     0: Agent, 1: Model, 2: Effort, 3: Mode, 4: Name,
	//     5: User config, 6: Unified config, 7: Optimal context tokens,
	//     8: Flags, 9: Description, 10: Return to summary
	//     -> "jjjjjjj\r" (index 7: Optimal context tokens)
	//   askOptimalContextTokens: "-5\n" (invalid, re-prompts) then "40k\n"
	//   review actions: "j\r" -> Save
	createInput := "\r" +
		"sonnet\n" +
		"\r" +
		"\r" +
		"ctx-test\n" +
		"Context config test\n" +
		"jj\r" +
		"jjjjjjj\r" +
		"-5\n" +
		"40k\n" +
		"j\r"

	application, stdout, _ := newPresetTestApp(t, home, createInput)
	launched, err := application.presetWizard(context.Background(), bufio.NewReader(application.Stdin), home, presetDraft{}, wizardCreate)
	if err != nil {
		t.Fatalf("wizardCreate error: %v\noutput:\n%s", err, stdout.String())
	}
	if launched {
		t.Fatal("expected Save (not Save and start)")
	}
	out := stdout.String()
	if !strings.Contains(out, "25000 (default)") {
		t.Fatalf("expected review summary to show default 25000 (default), output:\n%s", out)
	}
	if !strings.Contains(out, "Error: invalid optimal context tokens") {
		t.Fatalf("expected validation error on -5 input, output:\n%s", out)
	}
	if !strings.Contains(out, "Optimal context tokens 40000") {
		t.Fatalf("expected updated review summary to show 40000, output:\n%s", out)
	}

	p, err := presets.Read(home, "ctx-test")
	if err != nil {
		t.Fatalf("presets.Read error: %v", err)
	}
	if p.OptimalContextTokens == nil || *p.OptimalContextTokens != 40000 {
		t.Fatalf("saved OptimalContextTokens = %v, want 40000", p.OptimalContextTokens)
	}
	rawBytes, err := os.ReadFile(presets.Path(home, "ctx-test"))
	if err != nil {
		t.Fatalf("ReadFile error: %v", err)
	}
	if !strings.Contains(string(rawBytes), "optimal_context_tokens: 40000\n") {
		t.Fatalf("PRESET.md missing optimal_context_tokens: 40000, got:\n%s", string(rawBytes))
	}

	// 2. View preset shows configured Optimal context tokens.
	viewApp, viewOut, _ := newPresetTestApp(t, home, "")
	viewApp.viewPreset(home, p)
	if !strings.Contains(viewOut.String(), "Optimal context tokens 40000") {
		t.Fatalf("viewPreset missing Optimal context tokens 40000, got:\n%s", viewOut.String())
	}

	// 3. Edit preset: disable via "0", verify "disabled (0)" and "optimal_context_tokens: 0".
	// Flow in wizardEdit:
	//   actions ["Save", "Back", "Cancel"]: "j\r" -> Back
	//   changeField (wizardEdit) fields (no "Name"):
	//     0: Agent, 1: Model, 2: Effort, 3: Mode,
	//     4: User config, 5: Unified config, 6: Optimal context tokens, ...
	//     -> "jjjjjj\r" (index 6)
	//   askOptimalContextTokens: "0\n"
	//   actions: "\r" -> Save
	disableInput := "j\r" + "jjjjjj\r" + "0\n" + "\r"
	editApp, editOut, _ := newPresetTestApp(t, home, disableInput)
	_, err = editApp.presetWizard(context.Background(), bufio.NewReader(editApp.Stdin), home, presetDraft{preset: p}, wizardEdit)
	if err != nil {
		t.Fatalf("wizardEdit (disable) error: %v\noutput:\n%s", err, editOut.String())
	}
	if !strings.Contains(editOut.String(), "Optimal context tokens disabled (0)") {
		t.Fatalf("expected disabled (0) in edit review, output:\n%s", editOut.String())
	}
	p, err = presets.Read(home, "ctx-test")
	if err != nil {
		t.Fatalf("presets.Read after disable error: %v", err)
	}
	if p.OptimalContextTokens == nil || *p.OptimalContextTokens != 0 {
		t.Fatalf("OptimalContextTokens after disable = %v, want 0", p.OptimalContextTokens)
	}
	rawBytes, err = os.ReadFile(presets.Path(home, "ctx-test"))
	if err != nil {
		t.Fatalf("ReadFile error: %v", err)
	}
	if !strings.Contains(string(rawBytes), "optimal_context_tokens: 0\n") {
		t.Fatalf("PRESET.md missing optimal_context_tokens: 0, got:\n%s", string(rawBytes))
	}

	// 4. Edit preset again: reset to default via empty input, verify omitted from PRESET.md.
	resetInput := "j\r" + "jjjjjj\r" + "\n" + "\r"
	resetApp, resetOut, _ := newPresetTestApp(t, home, resetInput)
	_, err = resetApp.presetWizard(context.Background(), bufio.NewReader(resetApp.Stdin), home, presetDraft{preset: p}, wizardEdit)
	if err != nil {
		t.Fatalf("wizardEdit (reset) error: %v\noutput:\n%s", err, resetOut.String())
	}
	if !strings.Contains(resetOut.String(), "Optimal context tokens 25000 (default)") {
		t.Fatalf("expected 25000 (default) in reset review, output:\n%s", resetOut.String())
	}
	p, err = presets.Read(home, "ctx-test")
	if err != nil {
		t.Fatalf("presets.Read after reset error: %v", err)
	}
	if p.OptimalContextTokens != nil {
		t.Fatalf("OptimalContextTokens after reset = %v, want nil", *p.OptimalContextTokens)
	}
	rawBytes, err = os.ReadFile(presets.Path(home, "ctx-test"))
	if err != nil {
		t.Fatalf("ReadFile error: %v", err)
	}
	if strings.Contains(string(rawBytes), "optimal_context_tokens") {
		t.Fatalf("PRESET.md should omit optimal_context_tokens when reset to default, got:\n%s", string(rawBytes))
	}
}

func TestPresetDuplicatePreservesOptimalContextTokens(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("SM_CLI_INSTALL_ROOT", "")

	v := 60000
	orig := presets.Preset{
		Name:                 "orig",
		Description:          "Original preset",
		Agent:                "claude",
		Model:                "sonnet",
		OptimalContextTokens: &v,
	}
	if err := presets.Create(home, orig); err != nil {
		t.Fatalf("presets.Create error: %v", err)
	}

	// Duplicate: name "dup\n", Save ("j\r")
	dupApp, dupOut, _ := newPresetTestApp(t, home, "dup\nj\r")
	_, err := dupApp.presetWizard(context.Background(), bufio.NewReader(dupApp.Stdin), home, presetDraft{preset: orig}, wizardCopy)
	if err != nil {
		t.Fatalf("wizardCopy error: %v\noutput:\n%s", err, dupOut.String())
	}
	dup, err := presets.Read(home, "dup")
	if err != nil {
		t.Fatalf("presets.Read(dup) error: %v", err)
	}
	if dup.OptimalContextTokens == nil || *dup.OptimalContextTokens != 60000 {
		t.Fatalf("duplicated OptimalContextTokens = %v, want 60000", dup.OptimalContextTokens)
	}
}

func TestPresetCLIShowAndListIncludeOptimalContextTokens(t *testing.T) {
	home := t.TempDir()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\necho 1.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SM_CLI_INSTALL_ROOT", "")

	custom := 50000
	disabled := 0
	for _, p := range []presets.Preset{
		{Name: "p-default", Description: "Default ctx", Agent: "claude", Model: "sonnet"},
		{Name: "p-custom", Description: "Custom ctx", Agent: "claude", Model: "sonnet", OptimalContextTokens: &custom},
		{Name: "p-disabled", Description: "Disabled ctx", Agent: "claude", Model: "sonnet", OptimalContextTokens: &disabled},
	} {
		if err := presets.Create(home, p); err != nil {
			t.Fatalf("presets.Create(%s) error: %v", p.Name, err)
		}
	}

	// JSON preset list
	listApp, listOut, _ := newPresetTestApp(t, home, "")
	listApp.Output = OutputJSON
	if err := listApp.presetList(home); err != nil {
		t.Fatalf("presetList error: %v", err)
	}
	var listed struct {
		Presets []map[string]any `json:"presets"`
	}
	if err := json.Unmarshal(listOut.Bytes(), &listed); err != nil {
		t.Fatalf("unmarshal presetList JSON: %v\nraw:\n%s", err, listOut.String())
	}
	gotByName := map[string]float64{}
	for _, item := range listed.Presets {
		gotByName[item["name"].(string)] = item["optimal_context_tokens"].(float64)
	}
	if gotByName["p-default"] != 25000 || gotByName["p-custom"] != 50000 || gotByName["p-disabled"] != 0 {
		t.Fatalf("presetList optimal_context_tokens = %v, want default=25000 custom=50000 disabled=0", gotByName)
	}

	// JSON preset show
	showJSONApp, showJSONOut, _ := newPresetTestApp(t, home, "")
	showJSONApp.Output = OutputJSON
	if err := showJSONApp.presetShow(home, "p-custom"); err != nil {
		t.Fatalf("presetShow JSON error: %v", err)
	}
	var shown map[string]any
	if err := json.Unmarshal(showJSONOut.Bytes(), &shown); err != nil {
		t.Fatalf("unmarshal presetShow JSON: %v", err)
	}
	if shown["optimal_context_tokens"].(float64) != 50000 {
		t.Fatalf("presetShow JSON optimal_context_tokens = %v, want 50000", shown["optimal_context_tokens"])
	}

	// Text preset show
	for _, tc := range []struct {
		name string
		want string
	}{
		{"p-default", "optimal_context_tokens: 25000 (default)"},
		{"p-custom", "optimal_context_tokens: 50000"},
		{"p-disabled", "optimal_context_tokens: disabled (0)"},
	} {
		showApp, showOut, _ := newPresetTestApp(t, home, "")
		if err := showApp.presetShow(home, tc.name); err != nil {
			t.Fatalf("presetShow(%s) error: %v", tc.name, err)
		}
		if !strings.Contains(showOut.String(), tc.want) {
			t.Fatalf("presetShow(%s) output missing %q:\n%s", tc.name, tc.want, showOut.String())
		}
	}

	// Ensure runtime.CommandPlan unused import not needed — sanity check fakeResumeRunner compiles cleanly.
	var _ runtime.Runner = &fakeResumeRunner{}
}
