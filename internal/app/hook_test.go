package app

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestAgyRoleHook(t *testing.T) {
	t.Run("unset or whitespace SM_AGY_SYSTEM_PROMPT emits nothing", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			value string
		}{
			{name: "empty", value: ""},
			{name: "whitespace", value: "   \n\t  "},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				t.Setenv("SM_SUBAGENT_HOME", "")
				t.Setenv("SM_AGY_SYSTEM_PROMPT", tc.value)

				var stdout, stderr bytes.Buffer
				application := New(false, strings.NewReader(""), &stdout, &stderr)
				if err := application.Run(context.Background(), []string{"hook", "__agy_role"}); err != nil {
					t.Fatalf("Run(hook __agy_role): %v", err)
				}
				if stdout.Len() != 0 {
					t.Fatalf("stdout = %q, want empty", stdout.String())
				}
				if stderr.Len() != 0 {
					t.Fatalf("stderr = %q, want empty", stderr.String())
				}
			})
		}
	})

	t.Run("set SM_AGY_SYSTEM_PROMPT emits injectSteps JSON", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("SM_SUBAGENT_HOME", "")
		const rawRole = "  You are a focused code reviewer.\nFollow repository conventions.  "
		const wantRole = "You are a focused code reviewer.\nFollow repository conventions."
		t.Setenv("SM_AGY_SYSTEM_PROMPT", rawRole)

		var stdout, stderr bytes.Buffer
		application := New(false, strings.NewReader(""), &stdout, &stderr)
		if err := application.Run(context.Background(), []string{"hook", "__agy_role"}); err != nil {
			t.Fatalf("Run(hook __agy_role): %v", err)
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}

		var payload struct {
			InjectSteps []struct {
				SystemMessage struct {
					SystemMessage string `json:"systemMessage"`
				} `json:"systemMessage"`
			} `json:"injectSteps"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
			t.Fatalf("unmarshal stdout %q: %v", stdout.String(), err)
		}
		if len(payload.InjectSteps) != 1 {
			t.Fatalf("injectSteps len = %d, want 1 (raw=%q)", len(payload.InjectSteps), stdout.String())
		}
		if got := payload.InjectSteps[0].SystemMessage.SystemMessage; got != wantRole {
			t.Fatalf("injectSteps[0].systemMessage.systemMessage = %q, want %q", got, wantRole)
		}
	})
}
