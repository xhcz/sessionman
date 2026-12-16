package drivers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/runtime"
)

const piProviderQueryTimeout = 10 * time.Second

// PiUsage discovers all configured Pi providers (both OAuth subscriptions and API-key
// providers from auth.json and environment variables) and queries usage/balance endpoints
// concurrently for every provider that exposes one.
type PiUsage struct {
	HTTPClient *http.Client
	ConfigDir  string
	Getenv     func(string) string
	Now        func() time.Time

	// Overridable base URLs for testing.
	OpenRouterBaseURL  string
	OpenAICodexBaseURL string
	AnthropicBaseURL   string
	GitHubAPIBaseURL   string
	DeepSeekBaseURL    string
	MoonshotAIBaseURL  string
	MoonshotCNBaseURL  string
}

type piAuthEntry struct {
	Type          string `json:"type"`
	Access        string `json:"access"`
	Refresh       string `json:"refresh"`
	Expires       int64  `json:"expires"`
	Key           string `json:"key"`
	AccountID     string `json:"accountId"`
	EnterpriseURL string `json:"enterpriseUrl"`
}

type piProviderCred struct {
	Provider      string
	Kind          string // "oauth" or "api_key"
	Secret        string // API key or OAuth access token
	Refresh       string // GitHub OAuth refresh token
	ExpiresMs     int64
	AccountID     string
	EnterpriseURL string
}

// Known Pi environment variable mappings from @earendil-works/pi-ai env-api-keys.js.
var piEnvProviders = []struct {
	provider string
	envVar   string
	kind     string
}{
	{provider: "openrouter", envVar: "OPENROUTER_API_KEY", kind: "api_key"},
	{provider: "anthropic", envVar: "ANTHROPIC_OAUTH_TOKEN", kind: "oauth"},
	{provider: "anthropic", envVar: "ANTHROPIC_API_KEY", kind: "api_key"},
	{provider: "github-copilot", envVar: "COPILOT_GITHUB_TOKEN", kind: "oauth"},
	{provider: "deepseek", envVar: "DEEPSEEK_API_KEY", kind: "api_key"},
	{provider: "moonshotai", envVar: "MOONSHOT_API_KEY", kind: "api_key"},
	{provider: "openai", envVar: "OPENAI_API_KEY", kind: "api_key"},
	{provider: "google", envVar: "GEMINI_API_KEY", kind: "api_key"},
	{provider: "xai", envVar: "XAI_API_KEY", kind: "api_key"},
	{provider: "kimi-coding", envVar: "KIMI_API_KEY", kind: "api_key"},
	{provider: "baseten", envVar: "BASETEN_API_KEY", kind: "api_key"},
	{provider: "groq", envVar: "GROQ_API_KEY", kind: "api_key"},
	{provider: "cerebras", envVar: "CEREBRAS_API_KEY", kind: "api_key"},
	{provider: "mistral", envVar: "MISTRAL_API_KEY", kind: "api_key"},
	{provider: "fireworks", envVar: "FIREWORKS_API_KEY", kind: "api_key"},
	{provider: "together", envVar: "TOGETHER_API_KEY", kind: "api_key"},
	{provider: "minimax", envVar: "MINIMAX_API_KEY", kind: "api_key"},
	{provider: "minimax-cn", envVar: "MINIMAX_CN_API_KEY", kind: "api_key"},
	{provider: "zai", envVar: "ZAI_API_KEY", kind: "api_key"},
	{provider: "zai-coding-cn", envVar: "ZAI_CODING_CN_API_KEY", kind: "api_key"},
	{provider: "huggingface", envVar: "HF_TOKEN", kind: "api_key"},
	{provider: "nvidia", envVar: "NVIDIA_API_KEY", kind: "api_key"},
	{provider: "opencode", envVar: "OPENCODE_API_KEY", kind: "api_key"},
	{provider: "vercel-ai-gateway", envVar: "AI_GATEWAY_API_KEY", kind: "api_key"},
}

func (u PiUsage) Usage(ctx context.Context, _ runtime.Runner) (runtime.UsageReport, error) {
	getenv := u.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	nowFn := u.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	client := u.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: piProviderQueryTimeout}
	}

	authDir := u.resolveAuthDir()
	creds, err := u.discoverCredentials(authDir, getenv)
	if err != nil {
		return runtime.UsageReport{}, err
	}
	if len(creds) == 0 {
		return runtime.UsageReport{}, fmt.Errorf("no Pi provider credentials configured")
	}

	defaultProvider := u.readDefaultProvider(authDir)

	type providerResult struct {
		provider string
		group    *runtime.UsageGroup
		err      error
		skipped  bool
	}

	var queryable []piProviderCred
	var unsupported []string

	for _, c := range creds {
		if u.canQuery(c) {
			queryable = append(queryable, c)
		} else {
			unsupported = append(unsupported, c.Provider)
		}
	}
	slices.Sort(unsupported)

	if len(queryable) == 0 {
		return runtime.UsageReport{
			Agent:     "pi",
			Supported: true,
			Note:      fmt.Sprintf("Configured providers (%s) do not expose a quota or balance API.", strings.Join(unsupported, ", ")),
		}, nil
	}

	queryCtx, cancel := context.WithTimeout(ctx, usageQueryTimeout)
	defer cancel()

	results := make([]providerResult, len(queryable))
	var wg sync.WaitGroup
	for i, cred := range queryable {
		wg.Add(1)
		go func(idx int, c piProviderCred) {
			defer wg.Done()
			group, skipped, err := u.queryProvider(queryCtx, client, c, nowFn())
			results[idx] = providerResult{
				provider: c.Provider,
				group:    group,
				skipped:  skipped,
				err:      err,
			}
		}(i, cred)
	}
	wg.Wait()

	orderIndex := map[string]int{
		"openrouter":     1,
		"openai-codex":   2,
		"anthropic":      3,
		"github-copilot": 4,
		"deepseek":       5,
		"moonshotai":     6,
		"moonshotai-cn":  7,
	}

	var groups []runtime.UsageGroup
	var groupOrder []string
	var failures []string

	for _, res := range results {
		if res.err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", res.provider, res.err))
			continue
		}
		if res.skipped || res.group == nil || len(res.group.Windows) == 0 {
			continue
		}
		groups = append(groups, *res.group)
		groupOrder = append(groupOrder, res.provider)
	}

	if len(groups) == 0 {
		if len(failures) > 0 {
			return runtime.UsageReport{}, fmt.Errorf("read Pi usage: %s", strings.Join(failures, "; "))
		}
		note := "No active Pi provider usage data available."
		if len(unsupported) > 0 {
			note = fmt.Sprintf("Configured providers (%s) do not expose a quota or balance API.", strings.Join(unsupported, ", "))
		}
		return runtime.UsageReport{
			Agent:     "pi",
			Supported: true,
			Note:      note,
		}, nil
	}

	// Sort groups: defaultProvider first, then canonical provider order.
	type paired struct {
		provider string
		group    runtime.UsageGroup
	}
	items := make([]paired, len(groups))
	for i := range groups {
		items[i] = paired{provider: groupOrder[i], group: groups[i]}
	}
	slices.SortStableFunc(items, func(a, b paired) int {
		if defaultProvider != "" {
			if a.provider == defaultProvider && b.provider != defaultProvider {
				return -1
			}
			if b.provider == defaultProvider && a.provider != defaultProvider {
				return 1
			}
		}
		oa, oka := orderIndex[a.provider]
		ob, okb := orderIndex[b.provider]
		if !oka {
			oa = 99
		}
		if !okb {
			ob = 99
		}
		if oa != ob {
			if oa < ob {
				return -1
			}
			return 1
		}
		return strings.Compare(a.provider, b.provider)
	})
	sorted := make([]runtime.UsageGroup, len(items))
	for i, it := range items {
		sorted[i] = it.group
	}

	return runtime.UsageReport{
		Agent:     "pi",
		Supported: true,
		Groups:    sorted,
		Note:      strings.Join(failures, "; "),
	}, nil
}

// resolveAuthDir returns Pi's native credential directory (auth.json always stays in the user's
// native root even when ApplyToProcess sets PI_CODING_AGENT_DIR to a shadow directory).
func (u PiUsage) resolveAuthDir() string {
	if u.ConfigDir != "" {
		return u.ConfigDir
	}
	return nativedirs.NativeRoot("pi", "")
}

func (u PiUsage) readDefaultProvider(authDir string) string {
	if u.ConfigDir == "" {
		if ad := nativedirs.Cached("pi"); ad != nil && ad.ConfigDir != "" {
			if p := readPiDefaultProvider(filepath.Join(ad.ConfigDir, "settings.json")); p != "" {
				return p
			}
		}
	}
	return readPiDefaultProvider(filepath.Join(authDir, "settings.json"))
}

func readPiDefaultProvider(settingsPath string) string {
	var settings struct {
		Provider string `json:"defaultProvider"`
	}
	if !readSettings(settingsPath, &settings) {
		return ""
	}
	return strings.TrimSpace(settings.Provider)
}

func (u PiUsage) discoverCredentials(configDir string, getenv func(string) string) ([]piProviderCred, error) {
	byProvider := make(map[string]piProviderCred)

	// 1. Read auth.json (highest precedence, matching Pi AuthStorage).
	data, err := os.ReadFile(filepath.Join(configDir, "auth.json"))
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read Pi auth.json: %w", err)
	}
	if err == nil {
		var entries map[string]piAuthEntry
		if err := json.Unmarshal(data, &entries); err != nil {
			return nil, fmt.Errorf("parse Pi auth.json: %w", err)
		}
		for provider, entry := range entries {
			provider = strings.TrimSpace(provider)
			if provider == "" {
				continue
			}
			switch entry.Type {
			case "oauth":
				secret := strings.TrimSpace(entry.Access)
				refresh := strings.TrimSpace(entry.Refresh)
				if secret == "" && refresh == "" {
					continue
				}
				byProvider[provider] = piProviderCred{
					Provider:      provider,
					Kind:          "oauth",
					Secret:        secret,
					Refresh:       refresh,
					ExpiresMs:     entry.Expires,
					AccountID:     strings.TrimSpace(entry.AccountID),
					EnterpriseURL: strings.TrimSpace(entry.EnterpriseURL),
				}
			case "api_key":
				key := resolvePiConfigKey(entry.Key, getenv)
				if key == "" {
					continue
				}
				byProvider[provider] = piProviderCred{
					Provider: provider,
					Kind:     "api_key",
					Secret:   key,
				}
			}
		}
	}
	// 2. Discover env-based credentials when not already in auth.json.
	for _, spec := range piEnvProviders {
		if _, exists := byProvider[spec.provider]; exists {
			continue
		}
		val := strings.TrimSpace(getenv(spec.envVar))
		if val == "" {
			continue
		}
		byProvider[spec.provider] = piProviderCred{
			Provider: spec.provider,
			Kind:     spec.kind,
			Secret:   val,
		}
	}

	out := make([]piProviderCred, 0, len(byProvider))
	for _, c := range byProvider {
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b piProviderCred) int {
		return strings.Compare(a.Provider, b.Provider)
	})
	return out, nil
}

// resolvePiConfigKey safely resolves literal keys or env var references without executing !commands.
func resolvePiConfigKey(raw string, getenv func(string) string) string {
	val := strings.TrimSpace(raw)
	if val == "" || strings.HasPrefix(val, "!") {
		return ""
	}
	if envVal := strings.TrimSpace(getenv(val)); envVal != "" {
		return envVal
	}
	return val
}

func (u PiUsage) canQuery(c piProviderCred) bool {
	switch c.Provider {
	case "openrouter":
		return c.Secret != ""
	case "openai-codex":
		return c.Kind == "oauth" && c.Secret != ""
	case "anthropic":
		return c.Kind == "oauth" && c.Secret != ""
	case "github-copilot":
		return c.Refresh != "" || c.Secret != ""
	case "deepseek":
		return c.Secret != ""
	case "moonshotai", "moonshotai-cn":
		return c.Secret != ""
	default:
		return false
	}
}

func (u PiUsage) queryProvider(ctx context.Context, client *http.Client, c piProviderCred, now time.Time) (*runtime.UsageGroup, bool, error) {
	switch c.Provider {
	case "openrouter":
		return u.queryOpenRouter(ctx, client, c.Secret)
	case "openai-codex":
		if c.ExpiresMs > 0 && now.UnixMilli() >= c.ExpiresMs {
			return nil, true, fmt.Errorf("OAuth session expired")
		}
		return u.queryOpenAICodex(ctx, client, c.Secret, c.AccountID)
	case "anthropic":
		if c.ExpiresMs > 0 && now.UnixMilli() >= c.ExpiresMs {
			return nil, true, fmt.Errorf("OAuth session expired")
		}
		return u.queryAnthropicOAuth(ctx, client, c.Secret)
	case "github-copilot":
		token := c.Refresh
		if token == "" {
			token = c.Secret
		}
		return u.queryGitHubCopilot(ctx, client, token, c.EnterpriseURL)
	case "deepseek":
		return u.queryDeepSeek(ctx, client, c.Secret)
	case "moonshotai":
		return u.queryMoonshot(ctx, client, c.Secret, false)
	case "moonshotai-cn":
		return u.queryMoonshot(ctx, client, c.Secret, true)
	default:
		return nil, true, nil
	}
}

func (u PiUsage) queryOpenRouter(ctx context.Context, client *http.Client, apiKey string) (*runtime.UsageGroup, bool, error) {
	base := strings.TrimRight(u.OpenRouterBaseURL, "/")
	if base == "" {
		base = "https://openrouter.ai"
	}

	type creditsPayload struct {
		Data struct {
			TotalCredits float64 `json:"total_credits"`
			TotalUsage   float64 `json:"total_usage"`
		} `json:"data"`
	}
	type keyPayload struct {
		Data struct {
			Limit                  *float64 `json:"limit"`
			LimitRemaining         *float64 `json:"limit_remaining"`
			LimitReset             string   `json:"limit_reset"`
			Usage                  float64  `json:"usage"`
			UsageMonthly           float64  `json:"usage_monthly"`
			IsFreeTier             bool     `json:"is_free_tier"`
			FreeModelDailyRequests *struct {
				Used      int `json:"used"`
				Limit     int `json:"limit"`
				Remaining int `json:"remaining"`
			} `json:"free_model_daily_requests"`
		} `json:"data"`
	}

	var (
		creditsRes creditsPayload
		creditsErr error
		keyRes     keyPayload
		keyErr     error
		wg         sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		creditsErr = piHTTPGetJSON(ctx, client, base+"/api/v1/credits", map[string]string{
			"Authorization": "Bearer " + apiKey,
		}, &creditsRes)
	}()
	go func() {
		defer wg.Done()
		keyErr = piHTTPGetJSON(ctx, client, base+"/api/v1/key", map[string]string{
			"Authorization": "Bearer " + apiKey,
		}, &keyRes)
	}()
	wg.Wait()

	if creditsErr != nil && keyErr != nil {
		return nil, false, creditsErr
	}

	var windows []runtime.UsageWindow

	if creditsErr == nil {
		total := roundAmount(creditsRes.Data.TotalCredits)
		used := roundAmount(creditsRes.Data.TotalUsage)
		remaining := roundAmount(math.Max(0, creditsRes.Data.TotalCredits-creditsRes.Data.TotalUsage))
		w := runtime.UsageWindow{
			ID:              "openrouter-credits",
			Name:            "Account Credits",
			Unit:            "USD",
			UsedAmount:      floatPtr(used),
			RemainingAmount: floatPtr(remaining),
			LimitAmount:     floatPtr(total),
		}
		if creditsRes.Data.TotalCredits > 0 {
			remPct := clampPercent(roundPercent((remaining / creditsRes.Data.TotalCredits) * 100))
			w.RemainingPercent = floatPtr(remPct)
			w.UsedPercent = floatPtr(clampPercent(roundPercent(100 - remPct)))
		}
		windows = append(windows, w)
	}

	if keyErr == nil {
		kd := keyRes.Data
		if kd.Limit != nil && *kd.Limit > 0 {
			limit := roundAmount(*kd.Limit)
			var rem float64
			if kd.LimitRemaining != nil {
				rem = roundAmount(math.Max(0, *kd.LimitRemaining))
			} else {
				rem = roundAmount(math.Max(0, *kd.Limit-kd.Usage))
			}
			used := roundAmount(math.Max(0, limit-rem))
			remPct := clampPercent(roundPercent((rem / *kd.Limit) * 100))
			windows = append(windows, runtime.UsageWindow{
				ID:               "openrouter-key-limit",
				Name:             "API Key Limit",
				Window:           kd.LimitReset,
				Unit:             "USD",
				LimitAmount:      floatPtr(limit),
				UsedAmount:       floatPtr(used),
				RemainingAmount:  floatPtr(rem),
				RemainingPercent: floatPtr(remPct),
				UsedPercent:      floatPtr(clampPercent(roundPercent(100 - remPct))),
			})
		} else if creditsErr != nil {
			// /credits unavailable (e.g. restricted key) and key has no cap: report key spend.
			windows = append(windows, runtime.UsageWindow{
				ID:         "openrouter-key-usage",
				Name:       "API Key Usage",
				Unit:       "USD",
				UsedAmount: floatPtr(roundAmount(kd.Usage)),
			})
		}
		// If the user has no paid credits (free tier), surface daily free request quota.
		if kd.IsFreeTier && (creditsErr != nil || creditsRes.Data.TotalCredits <= 0) &&
			kd.FreeModelDailyRequests != nil && kd.FreeModelDailyRequests.Limit > 0 {
			fdr := kd.FreeModelDailyRequests
			remPct := clampPercent(roundPercent(float64(fdr.Remaining) / float64(fdr.Limit) * 100))
			windows = append(windows, runtime.UsageWindow{
				ID:               "openrouter-free-daily",
				Name:             "Free Daily Requests",
				Window:           "daily",
				Unit:             "requests",
				LimitAmount:      floatPtr(float64(fdr.Limit)),
				UsedAmount:       floatPtr(float64(fdr.Used)),
				RemainingAmount:  floatPtr(float64(fdr.Remaining)),
				RemainingPercent: floatPtr(remPct),
				UsedPercent:      floatPtr(clampPercent(roundPercent(100 - remPct))),
			})
		}
	}

	if len(windows) == 0 {
		return nil, true, nil
	}
	return &runtime.UsageGroup{Name: "OpenRouter", Windows: windows}, false, nil
}

func (u PiUsage) queryOpenAICodex(ctx context.Context, client *http.Client, accessToken, accountID string) (*runtime.UsageGroup, bool, error) {
	base := strings.TrimRight(u.OpenAICodexBaseURL, "/")
	if base == "" {
		base = "https://chatgpt.com"
	}
	headers := map[string]string{
		"Authorization": "Bearer " + accessToken,
		"Accept":        "application/json",
	}
	if accountID != "" {
		headers["ChatGPT-Account-Id"] = accountID
	}

	type whamWindow struct {
		UsedPercent        float64 `json:"used_percent"`
		LimitWindowSeconds int     `json:"limit_window_seconds"`
		ResetAt            int64   `json:"reset_at"`
	}
	var payload struct {
		PlanType  string `json:"plan_type"`
		RateLimit *struct {
			PrimaryWindow   *whamWindow `json:"primary_window"`
			SecondaryWindow *whamWindow `json:"secondary_window"`
		} `json:"rate_limit"`
		Credits *struct {
			HasCredits bool            `json:"has_credits"`
			Unlimited  bool            `json:"unlimited"`
			Balance    json.RawMessage `json:"balance"`
		} `json:"credits"`
	}
	if err := piHTTPGetJSON(ctx, client, base+"/backend-api/wham/usage", headers, &payload); err != nil {
		return nil, false, err
	}

	var windows []runtime.UsageWindow
	if payload.RateLimit != nil {
		for _, w := range []*whamWindow{payload.RateLimit.PrimaryWindow, payload.RateLimit.SecondaryWindow} {
			if w == nil {
				continue
			}
			used := clampPercent(roundPercent(w.UsedPercent))
			rem := clampPercent(roundPercent(100 - used))
			mins := w.LimitWindowSeconds / 60
			windowTag, displayName := formatCodexWindowName(mins)
			var resetsAt string
			if w.ResetAt > 0 {
				resetsAt = time.Unix(w.ResetAt, 0).UTC().Format(time.RFC3339)
			}
			windows = append(windows, runtime.UsageWindow{
				ID:               "pi-codex-" + windowTag,
				Name:             displayName,
				Window:           windowTag,
				UsedPercent:      floatPtr(used),
				RemainingPercent: floatPtr(rem),
				ResetsAt:         resetsAt,
			})
		}
	}
	if payload.Credits != nil && payload.Credits.HasCredits {
		if payload.Credits.Unlimited {
			windows = append(windows, runtime.UsageWindow{
				ID:        "pi-codex-credits",
				Name:      "Credits",
				Unlimited: true,
			})
		} else if bal, ok := parseFlexibleFloat(payload.Credits.Balance); ok {
			windows = append(windows, runtime.UsageWindow{
				ID:              "pi-codex-credits",
				Name:            "Credits",
				Unit:            "USD",
				RemainingAmount: floatPtr(roundAmount(bal)),
			})
		}
	}
	if len(windows) == 0 {
		return nil, true, nil
	}
	groupName := "OpenAI Codex"
	if plan := strings.TrimSpace(payload.PlanType); plan != "" {
		groupName = fmt.Sprintf("OpenAI Codex (%s)", plan)
	}
	return &runtime.UsageGroup{Name: groupName, Windows: windows}, false, nil
}

func (u PiUsage) queryAnthropicOAuth(ctx context.Context, client *http.Client, accessToken string) (*runtime.UsageGroup, bool, error) {
	base := strings.TrimRight(u.AnthropicBaseURL, "/")
	if base == "" {
		base = "https://api.anthropic.com"
	}
	type claudeWindow struct {
		Utilization float64 `json:"utilization"`
		ResetsAt    string  `json:"resets_at"`
	}
	var payload struct {
		FiveHour *claudeWindow `json:"five_hour"`
		SevenDay *claudeWindow `json:"seven_day"`
	}
	headers := map[string]string{
		"Authorization":  "Bearer " + accessToken,
		"anthropic-beta": "oauth-2025-04-20",
		"Accept":         "application/json",
	}
	if err := piHTTPGetJSON(ctx, client, base+"/api/oauth/usage", headers, &payload); err != nil {
		return nil, false, err
	}

	var windows []runtime.UsageWindow
	if payload.FiveHour != nil {
		used := clampPercent(roundPercent(payload.FiveHour.Utilization))
		rem := clampPercent(roundPercent(100 - used))
		windows = append(windows, runtime.UsageWindow{
			ID:               "pi-claude-5h",
			Name:             "5-Hour Limit",
			Window:           "5h",
			UsedPercent:      floatPtr(used),
			RemainingPercent: floatPtr(rem),
			ResetsAt:         strings.TrimSpace(payload.FiveHour.ResetsAt),
		})
	}
	if payload.SevenDay != nil {
		used := clampPercent(roundPercent(payload.SevenDay.Utilization))
		rem := clampPercent(roundPercent(100 - used))
		windows = append(windows, runtime.UsageWindow{
			ID:               "pi-claude-weekly",
			Name:             "Weekly Limit",
			Window:           "weekly",
			UsedPercent:      floatPtr(used),
			RemainingPercent: floatPtr(rem),
			ResetsAt:         strings.TrimSpace(payload.SevenDay.ResetsAt),
		})
	}
	if len(windows) == 0 {
		return nil, true, nil
	}
	return &runtime.UsageGroup{Name: "Claude", Windows: windows}, false, nil
}

func (u PiUsage) queryGitHubCopilot(ctx context.Context, client *http.Client, token, enterpriseURL string) (*runtime.UsageGroup, bool, error) {
	base := strings.TrimRight(u.GitHubAPIBaseURL, "/")
	if base == "" {
		if domain := cleanDomain(enterpriseURL); domain != "" {
			base = "https://api." + domain
		} else {
			base = "https://api.github.com"
		}
	}

	type snapshot struct {
		Entitlement      float64 `json:"entitlement"`
		Remaining        float64 `json:"remaining"`
		PercentRemaining float64 `json:"percent_remaining"`
		Unlimited        bool    `json:"unlimited"`
	}
	var payload struct {
		CopilotPlan       string `json:"copilot_plan"`
		QuotaResetDateUTC string `json:"quota_reset_date_utc"`
		QuotaResetDate    string `json:"quota_reset_date"`
		QuotaSnapshots    struct {
			PremiumInteractions *snapshot `json:"premium_interactions"`
			Chat                *snapshot `json:"chat"`
		} `json:"quota_snapshots"`
	}
	headers := map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
		"User-Agent":    "SessionMan",
	}
	if err := piHTTPGetJSON(ctx, client, base+"/copilot_internal/user", headers, &payload); err != nil {
		return nil, false, err
	}

	resetsAt := strings.TrimSpace(payload.QuotaResetDateUTC)
	if resetsAt == "" {
		resetsAt = strings.TrimSpace(payload.QuotaResetDate)
	}

	var windows []runtime.UsageWindow
	addSnap := func(id, name string, s *snapshot) {
		if s == nil {
			return
		}
		if s.Unlimited {
			windows = append(windows, runtime.UsageWindow{
				ID:        id,
				Name:      name,
				Unlimited: true,
				ResetsAt:  resetsAt,
			})
			return
		}
		remPct := clampPercent(roundPercent(s.PercentRemaining))
		if remPct == 0 && s.Entitlement > 0 && s.Remaining > 0 {
			remPct = clampPercent(roundPercent((s.Remaining / s.Entitlement) * 100))
		}
		w := runtime.UsageWindow{
			ID:               id,
			Name:             name,
			Window:           "monthly",
			Unit:             "requests",
			RemainingPercent: floatPtr(remPct),
			UsedPercent:      floatPtr(clampPercent(roundPercent(100 - remPct))),
			ResetsAt:         resetsAt,
		}
		if s.Entitlement > 0 {
			w.LimitAmount = floatPtr(s.Entitlement)
			w.RemainingAmount = floatPtr(math.Max(0, s.Remaining))
			w.UsedAmount = floatPtr(math.Max(0, s.Entitlement-s.Remaining))
		}
		windows = append(windows, w)
	}

	addSnap("pi-copilot-premium", "Premium Requests", payload.QuotaSnapshots.PremiumInteractions)
	if payload.QuotaSnapshots.Chat != nil && !payload.QuotaSnapshots.Chat.Unlimited {
		addSnap("pi-copilot-chat", "Chat Requests", payload.QuotaSnapshots.Chat)
	}

	if len(windows) == 0 {
		return nil, true, nil
	}
	groupName := "GitHub Copilot"
	if plan := strings.TrimSpace(payload.CopilotPlan); plan != "" {
		groupName = fmt.Sprintf("GitHub Copilot (%s)", plan)
	}
	return &runtime.UsageGroup{Name: groupName, Windows: windows}, false, nil
}

func (u PiUsage) queryDeepSeek(ctx context.Context, client *http.Client, apiKey string) (*runtime.UsageGroup, bool, error) {
	base := strings.TrimRight(u.DeepSeekBaseURL, "/")
	if base == "" {
		base = "https://api.deepseek.com"
	}
	var payload struct {
		IsAvailable  bool `json:"is_available"`
		BalanceInfos []struct {
			Currency        string          `json:"currency"`
			TotalBalance    json.RawMessage `json:"total_balance"`
			GrantedBalance  json.RawMessage `json:"granted_balance"`
			ToppedUpBalance json.RawMessage `json:"topped_up_balance"`
		} `json:"balance_infos"`
	}
	if err := piHTTPGetJSON(ctx, client, base+"/user/balance", map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Accept":        "application/json",
	}, &payload); err != nil {
		return nil, false, err
	}

	var windows []runtime.UsageWindow
	for _, info := range payload.BalanceInfos {
		bal, ok := parseFlexibleFloat(info.TotalBalance)
		if !ok {
			continue
		}
		currency := strings.TrimSpace(info.Currency)
		if currency == "" {
			currency = "CNY"
		}
		windows = append(windows, runtime.UsageWindow{
			ID:              "pi-deepseek-" + strings.ToLower(currency),
			Name:            "Account Balance",
			Unit:            currency,
			RemainingAmount: floatPtr(roundAmount(bal)),
		})
	}
	if len(windows) == 0 {
		return nil, true, nil
	}
	return &runtime.UsageGroup{Name: "DeepSeek", Windows: windows}, false, nil
}

func (u PiUsage) queryMoonshot(ctx context.Context, client *http.Client, apiKey string, cn bool) (*runtime.UsageGroup, bool, error) {
	tryEndpoint := func(isCN bool) (*runtime.UsageGroup, error) {
		var base, currency string
		if isCN {
			base = strings.TrimRight(u.MoonshotCNBaseURL, "/")
			if base == "" {
				base = "https://api.moonshot.cn"
			}
			currency = "CNY"
		} else {
			base = strings.TrimRight(u.MoonshotAIBaseURL, "/")
			if base == "" {
				base = "https://api.moonshot.ai"
			}
			currency = "USD"
		}
		var payload struct {
			Data *struct {
				AvailableBalance json.RawMessage `json:"available_balance"`
			} `json:"data"`
		}
		if err := piHTTPGetJSON(ctx, client, base+"/v1/users/me/balance", map[string]string{
			"Authorization": "Bearer " + apiKey,
			"Accept":        "application/json",
		}, &payload); err != nil {
			return nil, err
		}
		if payload.Data == nil {
			return nil, fmt.Errorf("empty Moonshot balance payload")
		}
		bal, ok := parseFlexibleFloat(payload.Data.AvailableBalance)
		if !ok {
			return nil, fmt.Errorf("missing available_balance")
		}
		return &runtime.UsageGroup{
			Name: "Moonshot AI",
			Windows: []runtime.UsageWindow{{
				ID:              "pi-moonshot-balance",
				Name:            "Account Balance",
				Unit:            currency,
				RemainingAmount: floatPtr(roundAmount(bal)),
			}},
		}, nil
	}

	group, err := tryEndpoint(cn)
	if err != nil && !cn {
		// MOONSHOT_API_KEY is shared between .ai and .cn in Pi; fall back to .cn if .ai rejects it.
		if cnGroup, cnErr := tryEndpoint(true); cnErr == nil {
			return cnGroup, false, nil
		}
	}
	if err != nil {
		return nil, false, err
	}
	return group, false, nil
}

func piHTTPGetJSON(ctx context.Context, client *http.Client, url string, headers map[string]string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("decode JSON: %w", err)
	}
	return nil
}

func parseFlexibleFloat(raw json.RawMessage) (float64, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, false
	}
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return 0, false
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return v, true
	}
	v, err := strconv.ParseFloat(trimmed, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func roundAmount(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func cleanDomain(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimRight(s, "/")
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		s = s[:idx]
	}
	return s
}
