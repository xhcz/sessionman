package drivers

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/runtime"
)

func TestNormalizeModelsGuarantees(t *testing.T) {
	for _, tc := range []struct {
		name            string
		agent           string
		in              []runtime.Model
		wantRecommended string
		wantEfforts     map[string]string
	}{
		{
			name:  "native defaults kept",
			agent: "codex",
			in: []runtime.Model{
				{ID: "a", Efforts: []string{"low", "medium"}, DefaultEffort: "low"},
				{ID: "b", Efforts: []string{"low", "high"}, DefaultEffort: "high", Recommended: true},
			},
			wantRecommended: "b",
			wantEfforts:     map[string]string{"a": "low", "b": "high"},
		},
		{
			name:  "rule default and first model fallback",
			agent: "claude",
			in: []runtime.Model{
				{ID: "a", Efforts: []string{"low", "medium"}},
				{ID: "b", Efforts: []string{"medium", "high"}},
				{ID: "c", Efforts: []string{"high", "max"}},
				{ID: "d", DefaultEffort: "high"},
			},
			wantRecommended: "a",
			wantEfforts:     map[string]string{"a": "low", "b": "medium", "c": "high", "d": ""},
		},
		{
			name:  "native value outside efforts falls back to medium",
			agent: "pi",
			in: []runtime.Model{
				{ID: "a", Efforts: []string{"low", "medium"}, DefaultEffort: "off", Recommended: true},
				{ID: "b", Recommended: true},
			},
			wantRecommended: "a",
			wantEfforts:     map[string]string{"a": "medium", "b": ""},
		},
		{
			name:            "agent without rule",
			agent:           "dsh",
			in:              []runtime.Model{{ID: "a"}, {ID: "b", Efforts: []string{"x", "y"}}},
			wantRecommended: "a",
			wantEfforts:     map[string]string{"a": "", "b": "x"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeModels(tc.agent, tc.in)
			var recommended []string
			for _, model := range got {
				if model.Recommended {
					recommended = append(recommended, model.ID)
				}
				if want := tc.wantEfforts[model.ID]; model.DefaultEffort != want {
					t.Fatalf("%s default_effort = %q, want %q", model.ID, model.DefaultEffort, want)
				}
			}
			if !slices.Equal(recommended, []string{tc.wantRecommended}) {
				t.Fatalf("recommended = %v, want [%s]", recommended, tc.wantRecommended)
			}
		})
	}
	if got := normalizeModels("claude", nil); len(got) != 0 {
		t.Fatalf("empty list changed: %#v", got)
	}
}

func TestParseAGYModelsFoldsEffortVariants(t *testing.T) {
	output := "Fetching available models...\n" +
		"gemini-4-neon-high\tGemini 4 Neon (High)\n" +
		"gemini-4-neon-xhigh\tGemini 4 Neon (XHigh)\n" +
		"gemini-4-neon-medium\tGemini 4 Neon (Medium)\n" +
		"gemini-4-neon-low\tGemini 4 Neon (Low)\n" +
		"gemini-pro-orchestrator-neon\tOrchestrator (Neon)\n" +
		"gemini-pro-orchestrator\tOrchestrator (Carbon)\n" +
		"claude-opus-5-5-low\tClaude Opus 5.5 (Low)\n" +
		"claude-opus-5-5-high\tClaude Opus 5.5 (High)\n"
	models, err := parseAGYModels(output, "Claude Opus 5.5 (High)")
	if err != nil {
		t.Fatal(err)
	}
	want := []runtime.Model{
		{ID: "gemini-4-neon", DisplayName: "Gemini 4 Neon", Source: "agy models", Efforts: []string{"low", "medium", "high", "xhigh"}},
		{ID: "gemini-pro-orchestrator-neon", DisplayName: "Orchestrator (Neon)", Source: "agy models"},
		{ID: "gemini-pro-orchestrator", DisplayName: "Orchestrator (Carbon)", Source: "agy models"},
		{ID: "claude-opus-5-5", DisplayName: "Claude Opus 5.5", Source: "agy models", Efforts: []string{"low", "high"}, Recommended: true},
	}
	assertJSONEqual(t, models, want)

	normalized := normalizeModels("agy", models)
	if normalized[0].DefaultEffort != "medium" || normalized[3].DefaultEffort != "low" || !normalized[3].Recommended || normalized[0].Recommended {
		t.Fatalf("unexpected normalized agy models: %#v", normalized)
	}
}

func TestParsePiModelsThinkingColumnAndSettings(t *testing.T) {
	output := "provider  model   context  max-out  thinking  images\n" +
		"deepseek  flash   128K     16.4K    yes       no\n" +
		"openai    mini    128K     16.4K    no        yes\n" +
		"openai    big     128K     16.4K    yes       yes\n"
	models, err := parsePiModels(output, "pi")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(models[0].Efforts, agentparams.Agents["pi"].Efforts) || len(models[1].Efforts) != 0 {
		t.Fatalf("unexpected pi efforts: %#v", models)
	}
	settings := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(settings, []byte(`{"defaultProvider":"openai","defaultModel":"big","defaultThinkingLevel":"high"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	applyPiDefaults(models, settings)
	models = normalizeModels("pi", models)
	want := []runtime.Model{
		{ID: "deepseek/flash", Source: "pi", Efforts: agentparams.Agents["pi"].Efforts, DefaultEffort: "high"},
		{ID: "openai/mini", Source: "pi"},
		{ID: "openai/big", Source: "pi", Efforts: agentparams.Agents["pi"].Efforts, DefaultEffort: "high", Recommended: true},
	}
	assertJSONEqual(t, models, want)
}

type codexModelRunner struct {
	plan     runtime.CommandPlan
	response string
}

func (r *codexModelRunner) Execute(context.Context, runtime.CommandPlan, runtime.ExecuteOptions) (runtime.CommandResult, error) {
	return runtime.CommandResult{}, nil
}

func (r *codexModelRunner) ExecuteJSONRPC(_ context.Context, plan runtime.CommandPlan, _ []json.RawMessage, _ json.RawMessage) (json.RawMessage, error) {
	r.plan = plan
	return json.RawMessage(r.response), nil
}

func TestCodexModelsReadIsDefault(t *testing.T) {
	runner := &codexModelRunner{response: `{"id":2,"result":{"data":[
		{"id":"gpt-a","model":"gpt-a","displayName":"A","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"medium"}],"defaultReasoningEffort":"low","isDefault":false},
		{"id":"gpt-b","model":"gpt-b","displayName":"B","supportedReasoningEfforts":[{"reasoningEffort":"medium"}],"defaultReasoningEffort":"medium","isDefault":true}
	]}}`}
	models, err := NewRegistry().agents["codex"].Models.ListModels(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}
	if models[0].Recommended || !models[1].Recommended || models[0].DefaultEffort != "low" {
		t.Fatalf("unexpected codex models: %#v", models)
	}
	if !slices.Equal(runner.plan.Args, []string{"-c", `cli_auth_credentials_store="file"`, "app-server", "--stdio"}) {
		t.Fatalf("codex model/list args = %#v", runner.plan.Args)
	}
}

func TestCodexPlansUseFileCredentialStore(t *testing.T) {
	store := []string{"-c", `cli_auth_credentials_store="file"`}
	auth := NewRegistry().agents["codex"].Auth.(NativeAuth)
	for name, tc := range map[string]struct {
		plan runtime.CommandPlan
		want []string
	}{
		"login":  {auth.PlanLogin().Command, append(slices.Clone(store), "login")},
		"logout": {auth.PlanLogout().Command, append(slices.Clone(store), "logout")},
		"status": {auth.StatusCommand, append(slices.Clone(store), "login", "status")},
	} {
		if tc.plan.Executable != "codex" || tc.plan.Agent != "codex" || !slices.Equal(tc.plan.Args, tc.want) {
			t.Fatalf("%s plan = %#v, want args %#v", name, tc.plan, tc.want)
		}
	}
	for _, transport := range []agentparams.Transport{agentparams.Interactive, agentparams.Exec, agentparams.AppServer} {
		plan, err := agentparams.Build("codex", transport, agentparams.Request{Model: "gpt-b", Effort: "medium"})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(plan.Args[:2], store) {
			t.Fatalf("%s args = %#v, want file credential store first", transport, plan.Args)
		}
	}
}

func assertJSONEqual(t *testing.T, got, want any) {
	t.Helper()
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("got  %s\nwant %s", gotJSON, wantJSON)
	}
}
