package drivers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/runtime"
)

// The standalone CLI has no importable JS SDK. Ask its non-refreshing auth
// command about configured providers without requesting credential values.
func standalonePiAuth(ctx context.Context, runner runtime.Runner, binary string) (runtime.AuthStatus, error) {
	dir := nativedirs.NativeRoot("pi", "")
	candidates := map[string]bool{}
	var auth map[string]json.RawMessage
	if raw, err := os.ReadFile(filepath.Join(dir, "auth.json")); err == nil {
		if err := json.Unmarshal(raw, &auth); err != nil {
			return runtime.AuthStatus{}, fmt.Errorf("parse Pi auth.json: %w", err)
		}
		for provider := range auth {
			candidates[provider] = true
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return runtime.AuthStatus{}, err
	}
	// models.json can supply request authentication for custom providers.
	var custom struct{ Providers map[string]json.RawMessage }
	if readSettings(filepath.Join(dir, "models.json"), &custom) {
		for provider := range custom.Providers {
			candidates[provider] = true
		}
	}
	for _, spec := range piEnvProviders {
		if os.Getenv(spec.envVar) != "" {
			candidates[spec.provider] = true
		}
	}
	for _, entry := range os.Environ() {
		key, val, _ := strings.Cut(entry, "=")
		if prefix, ok := strings.CutSuffix(key, "_API_KEY"); ok && val != "" {
			candidates[strings.ToLower(strings.ReplaceAll(prefix, "_", "-"))] = true
		}
	}
	for key, provider := range map[string]string{
		"ANTHROPIC_AUTH_TOKEN":           "anthropic",
		"ANTHROPIC_FEDERATION_RULE_ID":   "anthropic",
		"AWS_PROFILE":                    "amazon-bedrock",
		"AWS_ACCESS_KEY_ID":              "amazon-bedrock",
		"AWS_BEARER_TOKEN_BEDROCK":       "amazon-bedrock",
		"GOOGLE_APPLICATION_CREDENTIALS": "google-vertex",
		"AZURE_OPENAI_API_KEY":           "azure",
	} {
		if os.Getenv(key) != "" {
			candidates[provider] = true
		}
	}
	status := runtime.AuthStatus{Supported: true, Providers: []runtime.AuthProvider{}}
	for _, provider := range slices.Sorted(maps.Keys(candidates)) {
		plan := runtime.CommandPlan{Agent: "pi", Executable: binary, Args: []string{"auth", "check", "--provider", provider, "--no-refresh", "--json"}}
		res, err := runner.Execute(ctx, plan, runtime.ExecuteOptions{SkipNativeDirs: true})
		var check struct{ Status, Reason, AuthType string }
		parseErr := json.Unmarshal([]byte(res.Stdout), &check)
		if err != nil && !(res.ExitCode == 1 && check.Status == "not_ready") && !(res.ExitCode == 2 && check.Status == "invalid") {
			return runtime.AuthStatus{}, fmt.Errorf("read Pi %s authentication: %w", provider, probeFailure(res, err))
		}
		if parseErr != nil {
			return runtime.AuthStatus{}, fmt.Errorf("parse Pi %s authentication: %w", provider, parseErr)
		}
		switch check.Status {
		case "ready":
			status.Providers = append(status.Providers, runtime.AuthProvider{ID: provider, Method: check.AuthType})
		case "not_ready":
			if check.Reason != "credentials_not_configured" && check.Reason != "provider_not_found" {
				return runtime.AuthStatus{}, fmt.Errorf("Pi %s authentication: %s", provider, check.Reason)
			}
		default:
			return runtime.AuthStatus{}, fmt.Errorf("Pi %s authentication: %s (%s)", provider, check.Status, check.Reason)
		}
	}
	return status, nil
}
