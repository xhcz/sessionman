package subagents

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xhcz/sessionman/internal/presets"
)

func TestExternalEventsMCP(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		enabled     bool
	}{
		{name: "unset"},
		{name: "disabled", value: "0"},
		{name: "enabled", value: "1", enabled: true},
		{name: "truthy", value: " YeS ", enabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(ExternalEventsEnv, tc.value)
			if tc.name == "unset" {
				if err := os.Unsetenv(ExternalEventsEnv); err != nil {
					t.Fatal(err)
				}
			}
			turns := make([]fakeTurnScript, 8)
			turns[7].blockCh = make(chan struct{})
			env := newTestEnv(t, presets.Preset{
				Name: "worker", Agent: "pi", Model: "openai-codex/gpt-5.6-luna",
				Description: "External event delivery test",
			}, turns, time.Minute)
			server := env.server
			checkGuidance := func(text, defaultHint string) {
				t.Helper()
				if tc.enabled {
					for _, want := range []string{"asynchronously delivers", "reports and messages", "wakes or steers", "end the current turn", "Do not run `sm wait`"} {
						if !strings.Contains(strings.ToLower(text), strings.ToLower(want)) {
							t.Errorf("missing %q in %q", want, text)
						}
					}
					if strings.Contains(text, "run `sm wait ax-") || strings.Contains(text, defaultHint) {
						t.Errorf("unexpected legacy wait guidance in %q", text)
					}
				} else if !strings.Contains(text, defaultHint) || strings.Contains(text, "asynchronously delivers") {
					t.Errorf("expected legacy wait guidance %q in %q", defaultHint, text)
				}
			}
			init, err := server.handle("initialize", json.RawMessage(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			checkGuidance(init.(map[string]any)["instructions"].(string), "run the `sm wait` command")
			tools, err := server.handle("tools/list", nil)
			if err != nil {
				t.Fatal(err)
			}
			descriptions := map[string]string{}
			for _, raw := range tools.(map[string]any)["tools"].([]any) {
				tool := raw.(map[string]any)
				descriptions[tool["name"].(string)] = tool["description"].(string)
			}
			startDescription := descriptions["StartExternalSubagent"]
			checkGuidance(startDescription, "run the returned `sm wait` command")
			if tc.enabled {
				for name, want := range map[string]string{
					"StartExternalSubagent":        "After a background start",
					"SendExternalSubagentMessage":  "End the current turn",
					"StopExternalSubagent":         "event cursor for the cancellation report",
					"ListExternalSubagentSessions": "includes its current event cursor",
				} {
					if desc := descriptions[name]; !strings.Contains(desc, want) {
						t.Errorf("%s description missing %q: %s", name, want, desc)
					}
				}
			}
			for _, name := range []string{"StopExternalSubagent", "ListExternalSubagentSessions", "TrimExternalSubagent"} {
				if desc := descriptions[name]; desc == "" || strings.Contains(strings.ToLower(desc), "end the current turn") {
					t.Errorf("unexpected %s description: %q", name, desc)
				}
			}

			call := func(name, args string) string {
				t.Helper()
				result, err := server.handle("tools/call", json.RawMessage(fmt.Sprintf(`{"name":%q,"arguments":%s}`, name, args)))
				if err != nil {
					t.Fatal(err)
				}
				out := result.(map[string]any)
				text := out["content"].([]any)[0].(map[string]any)["text"].(string)
				if out["isError"].(bool) {
					t.Fatalf("%s: %s", name, text)
				}
				return text
			}
			checkNoWake := func(text string) {
				t.Helper()
				if strings.Contains(strings.ToLower(text), "end the current turn") || strings.Contains(text, "sm wait") {
					t.Errorf("unexpected wake guidance in %q", text)
				}
			}
			checkCursor := func(text, id string, seq int, async bool) {
				t.Helper()
				wait := fmt.Sprintf("run `sm wait %s --after %d`", id, seq)
				if !tc.enabled || async {
					checkGuidance(text, wait)
				} else {
					checkNoWake(text)
				}
				if tc.enabled && !strings.Contains(text, fmt.Sprintf("ExternalSubagent %s event cursor seq=%d.", id, seq)) {
					t.Errorf("missing cursor for %s at seq=%d in %q", id, seq, text)
				}
			}
			target := func(name string) *ExternalSubagentState {
				t.Helper()
				agent, err := server.target(name)
				if err != nil {
					t.Fatal(err)
				}
				return agent
			}

			start := call("StartExternalSubagent", `{"timeout_seconds":60,"description":"background task","prompt":"run","model":"worker","name":"background"}`)
			agent := target("background")
			checkCursor(start, agent.ID, 0, true)
			first := waitForReports(t, agent.Dir, 1)[0]
			message := call("SendExternalSubagentMessage", `{"to":"background","message":"continue"}`)
			checkCursor(message, agent.ID, first.Seq, true)
			second := waitForReports(t, agent.Dir, 2)[1]
			list := call("ListExternalSubagentSessions", `{}`)
			if want := fmt.Sprintf("id=%s name=\"background\" status=idle preset=worker context=0%% last_event_seq=%d", agent.ID, second.Seq); list != want {
				t.Fatalf("compact list = %q, want %q", list, want)
			}
			detail := call("ListExternalSubagentSessions", `{"task_id":"background"}`)
			if !strings.Contains(detail, RenderEvent(second)) {
				t.Fatalf("full report missing from %s", detail)
			}
			checkNoWake(detail)

			trimArgs := `{"task_id":"background"}`
			trim := call("TrimExternalSubagent", trimArgs)
			checkNoWake(trim)
			if !strings.Contains(trim, "ExternalSubagent "+agent.ID+" was not trimmed.") || !strings.Contains(trim, "2 user turns") {
				t.Errorf("unexpected trim output: %s", trim)
			}
			if got := LastEventSeq(agent.Dir); got != second.Seq {
				t.Errorf("trim changed event cursor to %d, want %d", got, second.Seq)
			}

			for round := 3; round <= 6; round++ {
				call("SendExternalSubagentMessage", `{"to":"background","message":"continue"}`)
				waitForReports(t, agent.Dir, round)
			}
			beforeTrim := LastEventSeq(agent.Dir)
			trim = call("TrimExternalSubagent", trimArgs)
			checkNoWake(trim)
			if !strings.Contains(trim, "ExternalSubagent "+agent.ID+" trimmed successfully.") {
				t.Errorf("unexpected successful trim output: %s", trim)
			}
			if got := LastEventSeq(agent.Dir); got != beforeTrim {
				t.Errorf("successful trim changed event cursor to %d, want %d", got, beforeTrim)
			}

			// A later message distinguishes the current cursor from the last report.
			notice, err := controlCall(agent.Socket, controlRequest{Op: "message", Message: "final note"})
			if err != nil {
				t.Fatal(err)
			}
			stopArgs := `{"task_id":"background"}`
			out := call("StopExternalSubagent", stopArgs)
			if !strings.Contains(out, "Report status: cancelled.") {
				t.Fatalf("idle stop did not cancel: %s", out)
			}
			checkCursor(out, agent.ID, notice.Seq+1, false)
			waitForDaemonStopped(t, agent.Socket)
			deadline := time.Now().Add(5 * time.Second)
			for daemonAlive(agent.Dir) && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if daemonAlive(agent.Dir) {
				t.Fatal("idle agent daemon did not exit")
			}
			if out := call("StopExternalSubagent", stopArgs); !strings.Contains(out, "already ended (cancelled)") {
				t.Fatalf("repeated stop: %s", out)
			}

			foreground := call("StartExternalSubagent", `{"timeout_seconds":60,"description":"foreground task","prompt":"run","model":"worker","name":"foreground","run_in_background":false}`)
			agent = target("foreground")
			report := LastReport(agent.Dir)
			if report == nil {
				t.Fatal("foreground start returned without a report")
			}
			checkCursor(foreground, agent.ID, report.Seq, false)

			call("StartExternalSubagent", `{"timeout_seconds":60,"description":"running task","prompt":"keep running","model":"worker","name":"running"}`)
			agent = target("running")
			cancelled := call("StopExternalSubagent", `{"task_id":"running"}`)
			report = LastReport(agent.Dir)
			if report == nil || report.Status != "cancelled" || !strings.Contains(cancelled, "Report status: cancelled.") {
				t.Fatalf("running stop did not return a cancellation report: %s", cancelled)
			}
			checkCursor(cancelled, agent.ID, report.Seq, false)
		})
	}
}

func TestSpawnDaemonUnsetsExternalEvents(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("daemon probe uses a POSIX shell")
	}
	t.Setenv(ExternalEventsEnv, "1")
	t.Setenv("SM_SUBAGENT_OWNER_LEASE", "")
	dir := t.TempDir()
	exe := filepath.Join(dir, "probe")
	script := "#!/bin/sh\nprintf 'external events: %s\\n' \"\x24{" + ExternalEventsEnv + "-unset}\"\n"
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	agent := &ExternalSubagentState{ID: "ax-probe", Dir: dir}
	if err := WriteMeta(dir, AgentMeta{ID: agent.ID}); err != nil {
		t.Fatal(err)
	}
	server := &Server{Home: dir, axBinary: exe}
	if err := server.spawnDaemon(agent); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		log, err := os.ReadFile(filepath.Join(dir, "daemon.log"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(string(log), "\n") {
			if string(log) != "external events: unset\n" {
				t.Fatalf("daemon inherited %s: %s", ExternalEventsEnv, log)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("daemon did not report its environment")
}
