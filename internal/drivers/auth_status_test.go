package drivers

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/xhcz/sessionman/internal/runtime"
)

type stubAuthRunner struct {
	fn func(ctx context.Context, plan runtime.CommandPlan, options runtime.ExecuteOptions) (runtime.CommandResult, error)
}

func (s stubAuthRunner) Execute(ctx context.Context, plan runtime.CommandPlan, options runtime.ExecuteOptions) (runtime.CommandResult, error) {
	return s.fn(ctx, plan, options)
}

func TestAGYAuthStatus(t *testing.T) {
	t.Run("signed in via agy login --status", func(t *testing.T) {
		var gotArgs []string
		var gotSkipNative bool
		runner := stubAuthRunner{fn: func(_ context.Context, plan runtime.CommandPlan, options runtime.ExecuteOptions) (runtime.CommandResult, error) {
			gotArgs = plan.Args
			gotSkipNative = options.SkipNativeDirs
			return runtime.CommandResult{Stdout: "Signed in as user@example.com (Google OAuth).\n", ExitCode: 0}, nil
		}}
		st, err := (AGYAuth{}).Status(context.Background(), runner)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slices.Equal(gotArgs, []string{"login", "--status"}) {
			t.Fatalf("unexpected args: %v", gotArgs)
		}
		if !gotSkipNative {
			t.Fatalf("expected SkipNativeDirs=true")
		}
		if !st.Supported || len(st.Providers) != 1 || st.Providers[0].ID != "agy" {
			t.Fatalf("unexpected status: %#v", st)
		}
	})

	t.Run("signed out via agy login --status exit 1", func(t *testing.T) {
		runner := stubAuthRunner{fn: func(_ context.Context, _ runtime.CommandPlan, _ runtime.ExecuteOptions) (runtime.CommandResult, error) {
			return runtime.CommandResult{Stderr: "Not signed in.\n", ExitCode: 1}, errors.New("exit status 1")
		}}
		st, err := (AGYAuth{}).Status(context.Background(), runner)
		if err != nil {
			t.Fatalf("expected nil error for signed-out status, got: %v", err)
		}
		if !st.Supported || len(st.Providers) != 0 {
			t.Fatalf("expected signed-out status with empty providers, got: %#v", st)
		}
	})

	t.Run("spawn failure stays error", func(t *testing.T) {
		runner := stubAuthRunner{fn: func(_ context.Context, _ runtime.CommandPlan, _ runtime.ExecuteOptions) (runtime.CommandResult, error) {
			return runtime.CommandResult{ExitCode: -1}, errors.New("exec failed")
		}}
		if _, err := (AGYAuth{}).Status(context.Background(), runner); err == nil {
			t.Fatalf("expected error on spawn failure")
		}
	})

	t.Run("fallback to agy models when --status flag unsupported", func(t *testing.T) {
		calls := 0
		runner := stubAuthRunner{fn: func(_ context.Context, plan runtime.CommandPlan, _ runtime.ExecuteOptions) (runtime.CommandResult, error) {
			calls++
			if slices.Equal(plan.Args, []string{"login", "--status"}) {
				return runtime.CommandResult{Stderr: "flag provided but not defined: -status\n", ExitCode: 2}, errors.New("exit status 2")
			}
			return runtime.CommandResult{Stderr: "Not signed in. Run agy login.\n", ExitCode: 1}, errors.New("exit status 1")
		}}
		st, err := (AGYAuth{}).Status(context.Background(), runner)
		if err != nil {
			t.Fatalf("expected signed-out on fallback, got error: %v", err)
		}
		if calls != 2 || !st.Supported || len(st.Providers) != 0 {
			t.Fatalf("unexpected fallback result calls=%d st=%#v", calls, st)
		}
	})
}

func TestParsePiModelsWarningNoModelsAvailable(t *testing.T) {
	output := "Warning: No models available. Use /login to log into a provider via OAuth or API key.\nNo models available. Use /login to log into a provider via OAuth or API key.\n"
	models, err := parsePiModels(output, "pi")
	if err != nil {
		t.Fatalf("expected nil error for no models available, got: %v", err)
	}
	if len(models) != 0 {
		t.Fatalf("expected 0 models, got: %#v", models)
	}
}

func TestClaudeRequiresBooleanAndPreservesFailure(t *testing.T) {
	for _, raw := range []string{"{}", "`bad`", `{"loggedIn":null}`, `{"loggedIn":"false"}`} {
		if _, err := parseClaudeAuthStatus(runtime.CommandResult{Stdout: raw}, nil); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	res := runtime.CommandResult{Stdout: `{"loggedIn":false}`, ExitCode: 1}
	st, err := parseClaudeAuthStatus(res, errors.New("exit 1"))
	if err != nil || len(st.Providers) != 0 {
		t.Fatalf("%v %v", st, err)
	}
	res.Stderr = "Keychain is locked"
	if _, err = parseClaudeAuthStatus(res, errors.New("exit 1")); err == nil || !strings.Contains(err.Error(), res.Stderr) {
		t.Fatalf("lost failure: %v", err)
	}
}

func TestAGYUnknownStatusNeverBecomesAuthenticated(t *testing.T) {
	for _, tc := range []struct {
		output string
		err    error
	}{
		{"Keychain is locked", errors.New("exit 1")}, {"unrecognized success", nil},
	} {
		runner := stubAuthRunner{fn: func(context.Context, runtime.CommandPlan, runtime.ExecuteOptions) (runtime.CommandResult, error) {
			return runtime.CommandResult{Stderr: tc.output}, tc.err
		}}
		st, err := (AGYAuth{}).Status(t.Context(), runner)
		if err == nil || !strings.Contains(err.Error(), tc.output) || len(st.Providers) != 0 {
			t.Fatalf("%v %v", st, err)
		}
	}
}

func TestPiModelsUsesNamedColumns(t *testing.T) {
	for _, table := range []string{"provider model\np m", "price model provider thinking extra\n1 m p yes new"} {
		items, err := parsePiModels(table, "pi")
		if err != nil || len(items) != 1 || items[0].ID != "p/m" {
			t.Fatalf("%q: %v %v", table, items, err)
		}
	}
	if _, err := parsePiModels("provider extra\np 1", "pi"); err == nil {
		t.Fatal("accepted missing model column")
	}
}
