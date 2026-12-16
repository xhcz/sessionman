package drivers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPiUsageMultiProvider(t *testing.T) {
	dir := t.TempDir()
	authJSON := `{
		"openai-codex": {
			"type": "oauth",
			"access": "codex-tok",
			"refresh": "codex-ref",
			"expires": 9999999999000,
			"accountId": "acct_123"
		},
		"anthropic": {
			"type": "oauth",
			"access": "claude-tok",
			"refresh": "claude-ref",
			"expires": 9999999999000
		},
		"github-copilot": {
			"type": "oauth",
			"access": "copilot-short",
			"refresh": "gho_long_token",
			"expires": 9999999999000
		},
		"deepseek": {
			"type": "api_key",
			"key": "sk-ds-test"
		},
		"unsafe": {
			"type": "api_key",
			"key": "!echo should-never-run"
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(authJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"defaultProvider":"openrouter"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	orSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-or-test" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/credits":
			_, _ = w.Write([]byte(`{"data":{"total_credits":166,"total_usage":48.55}}`))
		case "/api/v1/key":
			_, _ = w.Write([]byte(`{"data":{"limit":50,"limit_remaining":30,"limit_reset":"monthly","usage":20,"is_free_tier":false}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer orSrv.Close()

	codexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer codex-tok" || r.Header.Get("ChatGPT-Account-Id") != "acct_123" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{
			"plan_type": "prolite",
			"rate_limit": {
				"primary_window": {"used_percent": 12, "limit_window_seconds": 18000, "reset_at": 1796700000},
				"secondary_window": {"used_percent": 25, "limit_window_seconds": 604800, "reset_at": 1797200000}
			}
		}`))
	}))
	defer codexSrv.Close()

	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer claude-tok" || r.Header.Get("anthropic-beta") != "oauth-2025-04-20" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{
			"five_hour": {"utilization": 20.0, "resets_at": "2026-12-08T16:00:00Z"},
			"seven_day": {"utilization": 45.5, "resets_at": "2026-12-13T00:00:00Z"}
		}`))
	}))
	defer anthSrv.Close()

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gho_long_token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{
			"copilot_plan": "individual",
			"quota_reset_date_utc": "2027-01-01T00:00:00Z",
			"quota_snapshots": {
				"premium_interactions": {"entitlement": 300, "remaining": 270, "percent_remaining": 90.0, "unlimited": false}
			}
		}`))
	}))
	defer ghSrv.Close()

	dsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-ds-test" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"42.50"}]}`))
	}))
	defer dsSrv.Close()

	env := map[string]string{
		"OPENROUTER_API_KEY": "sk-or-test",
		"GEMINI_API_KEY":     "gem-key",
	}

	driver := PiUsage{
		ConfigDir:          dir,
		Getenv:             func(k string) string { return env[k] },
		Now:                func() time.Time { return time.Unix(1796698000, 0) },
		OpenRouterBaseURL:  orSrv.URL,
		OpenAICodexBaseURL: codexSrv.URL,
		AnthropicBaseURL:   anthSrv.URL,
		GitHubAPIBaseURL:   ghSrv.URL,
		DeepSeekBaseURL:    dsSrv.URL,
	}

	report, err := driver.Usage(context.Background(), nil)
	if err != nil {
		t.Fatalf("PiUsage.Usage() error = %v", err)
	}
	if !report.Supported {
		t.Fatalf("expected Supported=true")
	}
	if len(report.Groups) != 5 {
		t.Fatalf("expected 5 groups, got %d: %+v", len(report.Groups), report.Groups)
	}
	// defaultProvider ("openrouter") must be sorted first.
	if report.Groups[0].Name != "OpenRouter" {
		t.Fatalf("expected first group OpenRouter, got %q", report.Groups[0].Name)
	}
	if len(report.Groups[0].Windows) != 2 {
		t.Fatalf("expected 2 OpenRouter windows (credits + key limit), got %d", len(report.Groups[0].Windows))
	}
	orCredits := report.Groups[0].Windows[0]
	if orCredits.RemainingAmount == nil || *orCredits.RemainingAmount != 117.45 {
		t.Fatalf("unexpected OpenRouter remaining amount: %+v", orCredits)
	}
	if orCredits.Unit != "USD" {
		t.Fatalf("expected Unit=USD, got %q", orCredits.Unit)
	}
	if orCredits.RemainingPercent == nil || *orCredits.RemainingPercent != 70.8 {
		t.Fatalf("expected RemainingPercent=70.8, got %+v", orCredits.RemainingPercent)
	}

	if report.Groups[1].Name != "OpenAI Codex (prolite)" {
		t.Fatalf("expected second group OpenAI Codex (prolite), got %q", report.Groups[1].Name)
	}
	if report.Groups[2].Name != "Claude" {
		t.Fatalf("expected third group Claude, got %q", report.Groups[2].Name)
	}
	if report.Groups[3].Name != "GitHub Copilot (individual)" {
		t.Fatalf("expected fourth group GitHub Copilot (individual), got %q", report.Groups[3].Name)
	}
	if report.Groups[4].Name != "DeepSeek" {
		t.Fatalf("expected fifth group DeepSeek, got %q", report.Groups[4].Name)
	}
	dsBal := report.Groups[4].Windows[0]
	if dsBal.RemainingAmount == nil || *dsBal.RemainingAmount != 42.5 || dsBal.Unit != "CNY" || dsBal.RemainingPercent != nil {
		t.Fatalf("unexpected DeepSeek balance window: %+v", dsBal)
	}
}

func TestPiUsagePartialFailureAndNonQueryableFallback(t *testing.T) {
	dir := t.TempDir()
	// Expired openai-codex OAuth + valid OpenRouter OAuth credential (type=oauth with access=key).
	authJSON := `{
		"openai-codex": {"type": "oauth", "access": "expired-tok", "expires": 1000},
		"openrouter": {"type": "oauth", "access": "sk-or-oauth", "expires": 9999999999000}
	}`
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(authJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	orSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/credits":
			_, _ = w.Write([]byte(`{"data":{"total_credits":20,"total_usage":5}}`))
		case "/api/v1/key":
			_, _ = w.Write([]byte(`{"data":{"limit":null,"usage":5,"is_free_tier":false}}`))
		}
	}))
	defer orSrv.Close()

	driver := PiUsage{
		ConfigDir:         dir,
		Getenv:            func(string) string { return "" },
		Now:               func() time.Time { return time.Unix(1796698000, 0) },
		OpenRouterBaseURL: orSrv.URL,
	}

	report, err := driver.Usage(context.Background(), nil)
	if err != nil {
		t.Fatalf("unexpected error when OpenRouter succeeds: %v", err)
	}
	if len(report.Groups) != 1 || report.Groups[0].Name != "OpenRouter" {
		t.Fatalf("expected only OpenRouter group, got %+v", report.Groups)
	}
	if !strings.Contains(report.Note, "openai-codex: OAuth session expired") {
		t.Fatalf("missing partial failure: %q", report.Note)
	}
}

func TestPiUsageOnlyNonQueryableProviders(t *testing.T) {
	dir := t.TempDir()
	env := map[string]string{
		"GEMINI_API_KEY":  "g-key",
		"BASETEN_API_KEY": "b-key",
	}
	driver := PiUsage{
		ConfigDir: dir,
		Getenv:    func(k string) string { return env[k] },
	}
	report, err := driver.Usage(context.Background(), nil)
	if err != nil {
		t.Fatalf("expected no error for non-queryable providers, got %v", err)
	}
	if !report.Supported || len(report.Groups) != 0 {
		t.Fatalf("expected Supported=true and 0 groups, got %+v", report)
	}
	if !strings.Contains(report.Note, "baseten") || !strings.Contains(report.Note, "google") {
		t.Fatalf("expected note listing providers, got %q", report.Note)
	}
}

func TestPiUsageMoonshotCNFallback(t *testing.T) {
	dir := t.TempDir()
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer aiSrv.Close()
	cnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"available_balance":88.8}}`))
	}))
	defer cnSrv.Close()

	driver := PiUsage{
		ConfigDir: dir,
		Getenv: func(k string) string {
			if k == "MOONSHOT_API_KEY" {
				return "ms-key"
			}
			return ""
		},
		MoonshotAIBaseURL: aiSrv.URL,
		MoonshotCNBaseURL: cnSrv.URL,
	}
	report, err := driver.Usage(context.Background(), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(report.Groups) != 1 || report.Groups[0].Windows[0].Unit != "CNY" || *report.Groups[0].Windows[0].RemainingAmount != 88.8 {
		t.Fatalf("unexpected Moonshot CN fallback result: %+v", report.Groups)
	}
}
